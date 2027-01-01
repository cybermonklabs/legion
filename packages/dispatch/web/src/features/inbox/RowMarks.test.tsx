import { expect } from "bun:test";
import { render } from "@testing-library/react";

import { test } from "../../__tests__/unmounting-test";
import { RowApprovalMark } from "./RowMarks";

test("the tooltip of a row's approval mark says all its words, which a narrow row cuts", () => {
  const { container } = render(
    <RowApprovalMark
      gate={[
        {
          approval: { carries_version: null, latest_version: 1, state: "approved", version: 1 },
          artifact_id: "artifact-1",
          step: "spec",
        },
        {
          approval: { carries_version: null, latest_version: 2, state: "stale", version: 1 },
          artifact_id: "artifact-2",
          step: "criteria",
        },
      ]}
    />
  );
  const mark = container.querySelector("[data-inbox-approval]");
  expect(mark?.textContent).toBe("Verification · Approved v1 · changed since");
  expect(mark?.getAttribute("title")).toBe("Verification · Approved v1 · changed since");
});
