import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { ruleDeclarations, topLevelBlocks } from "@legion/design/checks";

test("the bar stylesheet separates drawn height from the coarse hit target", () => {
  const css = readFileSync(new URL("../styles.css", import.meta.url), "utf8");
  const rules = topLevelBlocks(css);
  const isBarSizing = ({ prelude }: { prelude: string }) => prelude.startsWith(":is(.bar-control,");
  const base = rules.find(isBarSizing);
  const primaryCoarse = rules.find(({ prelude }) => prelude === "@media (pointer: coarse)");
  const primarySize = topLevelBlocks(primaryCoarse?.body ?? "").find(isBarSizing);
  const anyCoarse = rules.find(({ prelude }) => prelude === "@media (any-pointer: coarse)");
  const touchRules = topLevelBlocks(anyCoarse?.body ?? "");
  const touchSize = touchRules.find(isBarSizing);
  const touchArea = touchRules.find(({ prelude }) => prelude.endsWith("::after"));
  for (const [rule, expected] of [
    [
      base,
      {
        "--bar-control-height": "28px",
        "--bar-control-target": "var(--bar-control-height)",
        height: "var(--bar-control-height)",
        "min-height": "0",
      },
    ],
    [primarySize, { "--bar-control-height": "36px" }],
    [touchSize, { "--bar-control-target": "44px", "min-width": "var(--bar-control-target)" }],
    [
      touchArea,
      { height: "var(--bar-control-target)", width: "max(100%, var(--bar-control-target))" },
    ],
  ] as const) {
    const declarations = ruleDeclarations(rule?.body ?? "");
    expect(
      Object.fromEntries(declarations.map(({ property, value }) => [property, value]))
    ).toMatchObject(expected);
  }
  expect(ruleDeclarations(touchSize?.body ?? "").map(({ property }) => property)).not.toContain(
    "--bar-control-height"
  );
});
