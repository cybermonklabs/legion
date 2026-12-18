import { expect, test } from "bun:test";
import { render, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { openList } from "../../__tests__/list-picks";
import { READING_MATH_TEXT } from "../../__tests__/reading-math";
import type { Artifact } from "../../api/types";
import { ArtifactHeader } from "./ArtifactHeader";

test("artifact-version-summary: a version option keeps its multiline summary's math as characters", async () => {
  const artifact: Artifact = {
    created_at: "2026-09-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: null,
    kind: "doc",
    name: "Notes",
    primary: false,
    project: "CORE",
    ref_key: "CORE/notes",
    session_id: null,
    slug: "notes",
    versions: [
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-09-10T00:00:00Z",
        named: true,
        number: 1,
        summary: READING_MATH_TEXT,
      },
    ],
  };
  const view = render(
    <MemoryRouter>
      <ArtifactHeader artifact={artifact} highlight={false} showVersionPicker version={undefined}>
        {null}
      </ArtifactHeader>
    </MemoryRouter>
  );
  try {
    const list = await openList(userEvent.setup(), "Version");
    const option = within(list)
      .getAllByRole("option")
      .find((item) => item.textContent === `Version 1 — ${READING_MATH_TEXT}`);
    expect(option?.textContent).toBe(`Version 1 — ${READING_MATH_TEXT}`);
    expect(list.querySelector("[data-math]")).toBeNull();
  } finally {
    view.unmount();
  }
});
