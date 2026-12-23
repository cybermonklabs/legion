import { expect, test } from "bun:test";

import { shortThumbprint } from "./signins";

const fixturePath = new URL(
  "../../../../../../contracts/fixtures/short-thumbprint.json",
  import.meta.url
);

// The CLI reads the same table, so both surfaces let the person compare the same key label.
test("shortThumbprint answers each case of the shared fixture", async () => {
  const { cases } = (await Bun.file(fixturePath).json()) as {
    cases: { thumbprint: string; shown: string }[];
  };
  expect(cases.length).toBeGreaterThan(0);
  for (const { thumbprint, shown } of cases) {
    expect(`key ${shortThumbprint(thumbprint)}`).toBe(shown);
  }
});
