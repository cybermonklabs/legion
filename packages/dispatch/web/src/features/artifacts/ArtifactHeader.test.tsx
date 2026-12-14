import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { jump, onFakeClock } from "../../__tests__/fake-clock";
import type { Artifact } from "../../api/types";
import { setPeriodForTests } from "../../lib/periods";
import { ArtifactHeader } from "./ArtifactHeader";

const artifact: Artifact = {
  created_at: "2026-11-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: null,
  kind: "doc",
  name: "Launch notes",
  primary: false,
  project: "CORE",
  ref_key: "CORE/launch-notes",
  session_id: null,
  slug: "launch-notes",
  versions: [],
};

test("the highlight clears once its injected period passes, not before", async () => {
  const highlightMs = 71;
  setPeriodForTests("artifactHighlight", highlightMs);
  await onFakeClock(async () => {
    const view = render(
      <MemoryRouter>
        <ArtifactHeader artifact={artifact} highlight showVersionPicker={false} version={undefined}>
          {null}
        </ArtifactHeader>
      </MemoryRouter>
    );
    try {
      const header = view.getByTestId("artifact-header");
      await jump(highlightMs - 2);
      expect(header).toHaveAttribute("data-highlighted");
      await jump(0);
      expect(header).not.toHaveAttribute("data-highlighted");
    } finally {
      view.unmount();
    }
  });
});
