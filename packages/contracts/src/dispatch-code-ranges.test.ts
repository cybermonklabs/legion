import { expect, test } from "bun:test";

import { DISPATCH_CODE_RANGES } from "./dispatch-code-ranges";

// If this test fails because it is brittle, delete it.
test("the Go reader's code range table is the same table", async () => {
  const path = new URL(
    "../../envoy/internal/dispatch/text/testdata/dispatch-code-ranges.json",
    import.meta.url
  );
  expect(JSON.parse(await Bun.file(path).text())).toEqual([...DISPATCH_CODE_RANGES]);
});
