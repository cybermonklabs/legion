import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import type { ArtifactApproval } from "../../api/types";
import { RowApprovalMark } from "./RowMarks";

const STATES: readonly {
  readonly approval: ArtifactApproval | null;
  readonly words: string;
}[] = [
  {
    approval: { carries_version: 2, latest_version: 3, state: "approved", version: 2 },
    words: "Approved v2",
  },
  {
    approval: { carries_version: null, latest_version: 3, state: "stale", version: 2 },
    words: "Approved v2 · changed since",
  },
  {
    approval: { carries_version: null, latest_version: 3, state: "awaiting" },
    words: "Awaiting approval",
  },
  {
    approval: { carries_version: null, latest_version: 3, state: "changes_requested" },
    words: "Changes requested",
  },
  {
    approval: { carries_version: null, latest_version: 3, state: "draft" },
    words: "Not requested",
  },
  { approval: null, words: "Not requested" },
];

test.each([...STATES])(
  "the approval mark reads $words, as words and not as a control",
  ({ approval, words }) => {
    const view = render(
      <RowApprovalMark gate={[{ approval, artifact_id: approval === null ? null : "spec" }]} />
    );
    try {
      expect(view.container.textContent).toBe(words);
      expect(view.container.querySelector('button, [role="button"]')).toBeNull();
    } finally {
      view.unmount();
    }
  }
);

test("a gate with several steps names its first step that is not approved", () => {
  const view = render(
    <RowApprovalMark
      gate={[
        {
          approval: { carries_version: 2, latest_version: 2, state: "approved", version: 2 },
          artifact_id: "spec",
          step: "spec",
        },
        { approval: null, artifact_id: null, step: "criteria" },
        {
          approval: { carries_version: null, latest_version: 1, state: "awaiting" },
          artifact_id: "decisions",
          step: "decisions",
        },
      ]}
    />
  );
  try {
    expect(view.container.textContent).toBe("Verification · Not requested");
  } finally {
    view.unmount();
  }
});

test("a gate whose steps are all approved names its last step", () => {
  const view = render(
    <RowApprovalMark
      gate={[
        {
          approval: { carries_version: 2, latest_version: 2, state: "approved", version: 2 },
          artifact_id: "spec",
          step: "spec",
        },
        {
          approval: { carries_version: 1, latest_version: 1, state: "approved", version: 1 },
          artifact_id: "verification",
          step: "criteria",
        },
      ]}
    />
  );
  try {
    expect(view.container.textContent).toBe("Verification · Approved v1");
  } finally {
    view.unmount();
  }
});

test("a row with no gate field or with no gated step draws no approval mark", () => {
  const view = render(<RowApprovalMark gate={undefined} />);
  try {
    expect(view.container.textContent).toBe("");
    expect(view.container.firstChild).toBeNull();
    view.rerender(<RowApprovalMark gate={[]} />);
    expect(view.container.textContent).toBe("");
    expect(view.container.firstChild).toBeNull();
  } finally {
    view.unmount();
  }
});
