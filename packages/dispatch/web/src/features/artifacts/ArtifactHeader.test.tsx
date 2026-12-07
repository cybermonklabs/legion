// The landing highlight on the artifact page's header: the ring that answers "which of these is
// the artifact I asked for" (`ArtifactRoutePanel.tsx` arms it on the artifact an address names),
// two seconds long. `data-highlighted` stands on the header for exactly as long as the ring is
// painted, and both review layers wait for the `issue-artifact` page's header without it rather
// than for two seconds of wall clock (that route's `ready`, `e2e/review-routes.ts:380`). This
// holds the attribute to the ring: a mark that outlived the ring would stall that wait, and one
// that ended early would let a baseline be taken of a page still ringed.
import { afterEach, expect, test } from "bun:test";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import type { Artifact } from "../../api/types";
import { highlightRing } from "../../theme/classes";
import { ArtifactHeader } from "./ArtifactHeader";

afterEach(cleanup);

const artifact: Artifact = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

function renderHeader(highlight: boolean) {
  return render(
    <MemoryRouter>
      <ArtifactHeader
        artifact={artifact}
        highlight={highlight}
        isClosed={false}
        showVersionPicker
        version={undefined}
      >
        <p>the document</p>
      </ArtifactHeader>
    </MemoryRouter>
  );
}

test("the header carries data-highlighted for as long as it carries the ring", async () => {
  await onFakeClock(async () => {
    const view = renderHeader(true);

    try {
      const header = screen.getByTestId("artifact-header");
      expect(header.className).toContain(highlightRing);
      // Presence, not the value: the only reader is a presence selector
      // (`:not([data-highlighted])`, `e2e/review-routes.ts:380`), so a row that pinned the value
      // would fail on a change that no reader and no wait can see.
      expect(header.hasAttribute("data-highlighted")).toBe(true);

      // Two seconds of it, and no shorter.
      await tick(1_900);
      expect(header.className).toContain(highlightRing);
      expect(header.hasAttribute("data-highlighted")).toBe(true);

      // And gone at the end of them, the ring and the mark together.
      await tick(200);
      expect(header.className).not.toContain(highlightRing);
      expect(header.hasAttribute("data-highlighted")).toBe(false);
    } finally {
      view.unmount();
    }
  });
});

// A header drawn with no landing highlight - a project's document page, an agent's file - carries
// neither the ring nor the mark from its first frame, so a wait for either has nothing to wait out
// there.
test("a header with no landing highlight carries neither the ring nor the mark", () => {
  const view = renderHeader(false);

  try {
    const header = screen.getByTestId("artifact-header");
    expect(header.className).not.toContain(highlightRing);
    expect(header.hasAttribute("data-highlighted")).toBe(false);
  } finally {
    view.unmount();
  }
});
