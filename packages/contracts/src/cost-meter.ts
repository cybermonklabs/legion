import { writeFileSync } from "node:fs";

const totals: Record<string, { calls: number; ns: number; longest: number }> = {};
const started = Bun.nanoseconds();

setInterval(() => {
  if (Object.keys(totals).length === 0) return;
  const seconds = (Bun.nanoseconds() - started) / 1e9;
  writeFileSync(
    `/dev/shm/legion-cost-${process.pid}.json`,
    JSON.stringify({ main: process.argv.slice(0, 3), seconds, totals })
  );
}, 1000).unref();

export function metered<F extends (...args: never[]) => unknown>(name: string, f: F): F {
  return ((...args: Parameters<F>) => {
    const from = Bun.nanoseconds();
    try {
      return f(...args);
    } finally {
      const took = Bun.nanoseconds() - from;
      totals[name] ??= { calls: 0, ns: 0, longest: 0 };
      const total = totals[name];
      total.calls++;
      total.ns += took;
      total.longest = Math.max(total.longest, took);
    }
  }) as F;
}
