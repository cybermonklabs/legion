import { expect, test } from "bun:test";
import { holdAge } from "./present";

test("a wait's age reads in minutes, then hours, then days, and never below zero", () => {
  const minute = 60_000;
  expect(holdAge(-5 * minute)).toBe("for under 1 min");
  expect(holdAge(59_999)).toBe("for under 1 min");
  expect(holdAge(7 * minute)).toBe("for 7 min");
  expect(holdAge(3 * 60 * minute + 7 * minute)).toBe("for 3 h");
  expect(holdAge(47 * 60 * minute + 59 * minute)).toBe("for 47 h");
  expect(holdAge(6 * 24 * 60 * minute)).toBe("for 6 days");
});

test("times read in UTC to the minute, with the full time to the second for a title, whatever the machine's time zone", async () => {
  const at = "2026-12-23T19:47:42.775Z";
  const script = `const present = await import(${JSON.stringify(`${import.meta.dir}/present.ts`)});
    const at = ${JSON.stringify(at)};
    console.log(JSON.stringify([present.formatUtc(at), present.formatUtcFull(at)]));`;
  const child = Bun.spawnSync([process.execPath, "-e", script], {
    env: { ...process.env, TZ: "Pacific/Kiritimati" },
  });
  expect(child.stderr.toString()).toBe("");
  const [minute, full] = JSON.parse(child.stdout.toString()) as [string, string];
  expect(minute).toBe("23 Dec 19:47 UTC");
  expect(full).toBe("23 Dec 19:47:42 UTC");
});
