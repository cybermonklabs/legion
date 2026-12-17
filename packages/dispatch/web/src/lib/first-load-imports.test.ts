import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { dirname, join, relative } from "node:path";

// The transports (`api/client.ts`, `api/live-socket.ts`) write the read observation, and the
// browser timings that `api/client.ts` imports start the first-load record: either module importing
// an api module would make a cycle through the transports.
test("lib/first-load.ts and lib/read-observation.ts import no api module", () => {
  const web = join(import.meta.dir, "..");
  const found: string[] = [];
  for (const file of ["first-load.ts", "read-observation.ts"]) {
    const source = readFileSync(join(import.meta.dir, file), "utf8");
    const specifiers = [...source.matchAll(/(?:from|import)\s*\(?\s*"([^"]+)"/g)].map(
      (match) => match[1] ?? ""
    );
    expect(specifiers.length > 0 || file === "read-observation.ts").toBe(true);
    for (const specifier of specifiers) {
      if (!specifier.startsWith(".")) continue;
      const target = relative(web, join(dirname(join(import.meta.dir, file)), specifier));
      if (target === "api" || target.startsWith("api/")) found.push(`${file} imports ${specifier}`);
    }
  }
  expect(found).toEqual([]);
});
