import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { AskApproval } from "../../api/types";
import type { AskPalette } from "./ask-text";
import { EarlierApproval } from "./EarlierApproval";

const approval: AskApproval = {
  approved: {
    at: "2026-10-05T14:30:00Z",
    by: { id: "alice", kind: "user" },
    carries_version: null,
    version: 11,
  },
  artifact_id: "artifact-1",
  documents: null,
  name: "spec.md",
  requested_version: 12,
  version: 12,
};

let versions: { mockRestore: () => void };
beforeEach(() => {
  versions = spyOn(api, "getArtifactVersion").mockImplementation(() => new Promise(() => {}));
});
afterEach(() => versions.mockRestore());

test.each<[AskPalette, string | null]>([
  ["main", null],
  ["page", "page"],
])("Show diff is the shared disclosure, in the colours of its place: %s", async (palette, mark) => {
  renderWithQueries(
    <MemoryRouter>
      <EarlierApproval approval={approval} palette={palette} />
    </MemoryRouter>
  );
  const toggle = screen.getByRole("button", { expanded: false, name: "Show diff" });
  const triangle = toggle.firstElementChild;
  expect(toggle).toHaveAttribute("data-design-focus", "");
  expect(triangle?.tagName.toLowerCase()).toBe("svg");
  expect([toggle, triangle].map((part) => part?.getAttribute("data-palette"))).toEqual([
    mark,
    mark,
  ]);
  expect(versions).not.toHaveBeenCalled();
  await userEvent.setup().click(toggle);
  expect(screen.getByRole("button", { expanded: true, name: "Hide diff" })).toBe(toggle);
  expect(versions).toHaveBeenCalledTimes(2);
});
