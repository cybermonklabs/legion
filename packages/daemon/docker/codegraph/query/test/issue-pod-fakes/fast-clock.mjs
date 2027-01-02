// Preloaded (node --import) by the fake bun of test/issue-pod-check-verdict.test.mjs: the check's harness sees a clock
// that runs FAKE_CLOCK_SPEED (default 60) times faster, so its one-minute retry waits and its deadline pass in about a
// second. It changes Date (now and new Date()) and timers/promises' setTimeout, the clock and the wait the harness uses.
// With FAKE_CLOCK_SKIP=1 the clock runs at the real rate between waits, and each wait ends after 1/FAKE_CLOCK_SPEED of
// its time and then moves the clock on by the rest: the number of rounds that fit in the harness's deadline then does
// not depend on how long its calls take on a loaded machine.
import { createRequire, syncBuiltinESMExports } from "node:module";

const SPEED = Number(process.env.FAKE_CLOCK_SPEED || 60);
const SKIP = process.env.FAKE_CLOCK_SKIP === "1";
const RealDate = Date;
const start = RealDate.now();
let skipped = 0;
const virtual = () => (SKIP ? RealDate.now() + skipped : start + (RealDate.now() - start) * SPEED);

globalThis.Date = class FastDate extends RealDate {
  constructor(...args) {
    if (args.length === 0) super(virtual());
    else super(...args);
  }
  static now() {
    return virtual();
  }
};

const timers = createRequire(import.meta.url)("node:timers/promises");
const realSetTimeout = timers.setTimeout;
timers.setTimeout = async (ms, ...rest) => {
  const real = Math.ceil((ms ?? 1) / SPEED);
  const value = await realSetTimeout(real, ...rest);
  if (SKIP) skipped += Math.max(0, (ms ?? 1) - real);
  return value;
};
syncBuiltinESMExports();
