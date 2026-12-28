import { writeFileSync } from "node:fs";

import { Interrupted } from "./local-instance-support";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import type { ReviewSeed, VisualSeed } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { midnightToSeedAfter } from "./visual-day";

const path = process.argv[2];
if (path === undefined) {
  console.error("usage: bun e2e/visual-seed.ts <path to write the seed JSON to>");
  process.exit(2);
}

const stopping = new AbortController();
let stoppedWith: number | undefined;
for (const [signal, status] of [
  ["SIGINT", 130],
  ["SIGTERM", 143],
] as const) {
  process.once(signal, () => {
    stoppedWith = status;
    stopping.abort();
    setTimeout(() => process.exit(status), 0);
  });
}

async function seedOnOneDay(): Promise<{ readonly seed: ReviewSeed; readonly seededAt: number }> {
  const now = Date.now();
  const firstMidnight = midnightToSeedAfter(now, now);
  if (firstMidnight !== null) {
    console.error(
      `e2e/visual-seed.ts: it is ${new Date(now).toISOString()}, and a row's clock could reach ` +
        `past ${new Date(firstMidnight).toISOString()} however quickly the seed ran; ` +
        "seeding after that midnight."
    );
    await Bun.sleep(new Date(firstMidnight));
  }
  for (let attempt = 1; ; attempt += 1) {
    const startedAt = Date.now();
    await resetDatabase();
    const seed = await seedReviewRoutes({
      boundMs: Number.POSITIVE_INFINITY,
      signal: stopping.signal,
    }).catch((error: unknown) => {
      if (error instanceof Interrupted) {
        console.error(`e2e/visual-seed.ts was stopped: ${error.message}`);
        process.exit(stoppedWith ?? 130);
      }
      throw error;
    });
    const seededAt = Date.now();
    const midnight = midnightToSeedAfter(startedAt, seededAt);
    if (midnight === null) return { seed, seededAt };
    const refusal =
      `e2e/visual-seed.ts: the seed ran from ${new Date(startedAt).toISOString()} to ` +
      `${new Date(seededAt).toISOString()}, and a row's clock could reach past ` +
      `${new Date(midnight).toISOString()}, where its day headings would read "Yesterday"`;
    if (attempt === 2) {
      throw new Error(
        `${refusal}. This was the second seed, begun after a midnight with the whole day ahead ` +
          "of it, so this host's clock is not moving as Date.now() says."
      );
    }
    console.error(`${refusal}; seeding again after that midnight.`);
    await Bun.sleep(new Date(midnight));
  }
}

const { seed, seededAt } = await seedOnOneDay();

await sql("ANALYZE");

try {
  const written: VisualSeed = { ...seed, seededAt: new Date(seededAt).toISOString() };
  writeFileSync(path, `${JSON.stringify(written, null, 2)}\n`);
} catch (error) {
  console.error(`e2e/visual-seed.ts could not write the seed to ${path}: ${String(error)}`);
  process.exit(1);
}
console.error(`e2e/visual-seed.ts wrote the review corpus's ids to ${path}`);
