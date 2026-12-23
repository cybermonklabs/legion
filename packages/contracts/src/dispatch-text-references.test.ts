import { expect, test } from "bun:test";

import { DISPATCH_TEXT_REFERENCES } from "./dispatch-text-references";

test("the Go reader's text table is the same table", async () => {
  const path = new URL(
    "../../envoy/internal/dispatch/text/testdata/dispatch-text-references.json",
    import.meta.url
  );
  expect(JSON.parse(await Bun.file(path).text())).toEqual([...DISPATCH_TEXT_REFERENCES]);
});
