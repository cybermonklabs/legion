// Preloaded (node --import) by the fake bun of test/issue-pod-check-verdict.test.mjs: the check's harness sees a clock
// that runs FAKE_CLOCK_SPEED (default 60) times faster, so its one-minute retry waits and its deadline pass in about a
// second. It changes Date (now and new Date()) and timers/promises' setTimeout, the clock and the wait the harness uses.
import { createRequire, syncBuiltinESMExports } from "node:module";

const SPEED = Number(process.env.FAKE_CLOCK_SPEED || 60);
const RealDate = Date;
const start = RealDate.now();
const virtual = () => start + (RealDate.now() - start) * SPEED;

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
timers.setTimeout = (ms, ...rest) => realSetTimeout(Math.ceil((ms ?? 1) / SPEED), ...rest);
syncBuiltinESMExports();
