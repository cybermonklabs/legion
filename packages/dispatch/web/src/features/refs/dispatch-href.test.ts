import { expect, test } from "bun:test";
import { DISPATCH_HREF_REFERENCES } from "@legion/contracts/dispatch-href";

import { parseDispatchReference, referenceRouteFromHref } from "./routes";

test.each(DISPATCH_HREF_REFERENCES.map((row) => [row.href, row.ref] as const))(
  "%s names the same reference as %s",
  (href, ref) => {
    expect(referenceRouteFromHref(href, ["http://dispatch.test"])).toEqual(
      parseDispatchReference(ref)
    );
  }
);

test("an issue document href carrying both item parameters names nothing", () => {
  expect(
    referenceRouteFromHref("/issues/CORE-1/spec?comment=c1&ask=a1", ["http://dispatch.test"])
  ).toBeUndefined();
});
