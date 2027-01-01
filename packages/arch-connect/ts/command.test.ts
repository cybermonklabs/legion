import { expect, test } from "bun:test";
import { commandWords, pathWord } from "./command";

test("the generator command names no local path", () => {
  expect(
    commandWords(
      ["bun", "run", "packages/arch-connect/ts/main.ts"],
      [
        "--repo",
        "/srv/x/checkout",
        "--out=/srv/x/data/ts.generated.json",
        "--revision",
        "9cacb143182b",
        "--placement",
        "join/placement.ts.json",
      ]
    )
  ).toEqual([
    "bun",
    "run",
    "packages/arch-connect/ts/main.ts",
    "--repo",
    "checkout",
    "--out=ts.generated.json",
    "--revision",
    "9cacb143182b",
    "--placement",
    "join/placement.ts.json",
  ]);
  expect(pathWord("/srv/x/deps/node_modules")).toBe("node_modules");
});
