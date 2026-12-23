import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { probesOfFiles, refusedProbes } from "../zero-wait-probes";

const e2eDirectory = fileURLToPath(new URL("..", import.meta.url));
const fixture = "__tests__/fixtures/zero-wait-calls.fixture.ts";
const fixtureProbes = probesOfFiles(e2eDirectory, [fixture]);
const fixtureLines = readFileSync(join(e2eDirectory, fixture), "utf8").split("\n");

test("the planted calls stand on the lines the rows below read", () => {
  const planted: [number, string][] = [
    [20, "const text = (await menu.textContent()) ?? "],
    [22, 'if (((await menu.textContent()) ?? "").includes('],
    [24, "const shown = await menu.isVisible();"],
    [26, "if (Boolean(await menu.isVisible()))"],
    [28, "const label = await menu.textContent();"],
    [30, "if ((await menu.textContent())?.trim())"],
    [32, "await clickIfShown(menu, await menu.isVisible());"],
  ];
  for (const [line, text] of planted) expect(fixtureLines[line - 1]).toContain(text);
});

test("a call on the answer whose result decides is refused, in place and through a bound name", () => {
  expect(refusedProbes(fixtureProbes).map(({ probe }) => [probe.line, probe.name])).toEqual([
    [20, "textContent"],
    [22, "textContent"],
    [24, "isVisible"],
    [26, "isVisible"],
    [28, "textContent"],
    [30, "textContent"],
  ]);
});
