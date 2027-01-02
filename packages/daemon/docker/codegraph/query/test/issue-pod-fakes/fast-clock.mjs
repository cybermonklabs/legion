// Preloaded (node --import) by the fake bun of test/issue-pod-check-verdict.test.mjs: the check's harness sees a clock
// that runs at the real rate, except that each wait ends after 1/FAKE_CLOCK_SPEED (default 60) of its time and then
// moves the clock on by the rest, so its one-minute retry waits and its deadline pass in about a second, and the rounds
// of calls that fit in the deadline do not depend on how long the calls take on a loaded machine. It changes Date (now
// and new Date()) and timers/promises' setTimeout, the clock and the wait the harness uses.
import { createRequire, syncBuiltinESMExports } from "node:module";

const SPEED = Number(process.env.FAKE_CLOCK_SPEED || 60);
const RealDate = Date;
let skipped = 0;
const virtual = () => RealDate.now() + skipped;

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
  skipped += Math.max(0, (ms ?? 1) - real);
  return value;
};
syncBuiltinESMExports();
