import { expect, test } from "bun:test";

import { shareOf } from "../web/scripts/lint-eslint";

test("the shares hold each file once, those of one TypeScript program together", () => {
  const [app, build, tests] = [
    ["app.tsx", "features/doc/ProofDocument.tsx", "lib/paths.ts"],
    ["asset-sizes-in-build.ts"],
    ["__tests__/setup.ts", "app.test.tsx", "features/doc/doc-fixture.ts"],
  ].map((names) => names.map((name) => `packages/dispatch/web/src/${name}`));
  const ordered = [...(app ?? []), ...(build ?? []), ...(tests ?? [])];
  const files = [...ordered].sort();
  for (let total = 1; total <= 9; total += 1) {
    const shares = Array.from({ length: total }, (_, index) => shareOf(files, index, total));
    expect(shares.flat(), `${total} shares`).toEqual(ordered);
  }
});
