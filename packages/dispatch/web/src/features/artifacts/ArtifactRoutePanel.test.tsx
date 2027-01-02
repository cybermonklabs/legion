import { expect, test } from "bun:test";
import type { Artifact } from "@legion/contracts";
import { render } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { ArtifactRoutePanel } from "./ArtifactRoutePanel";
import { takeShownDocument } from "./fold-store";

const artifact: Artifact = {
  created_at: "2026-12-01T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "id-notes",
  issue_key: "CORE-1",
  kind: "doc",
  name: "notes.md",
  primary: false,
  project: "CORE",
  ref_key: "CORE-1/notes",
  session_id: null,
  slug: "notes",
  versions: [],
};

function panel(active: boolean) {
  return (
    <MemoryRouter>
      <ArtifactRoutePanel
        active={active}
        artifact={artifact}
        artifactFailure={{
          error: new Error("the read failed"),
          isFetching: false,
          refetch: async () => {},
        }}
        artifactPending={false}
        artifactRoute={{ key: "CORE-1", kind: "artifact", slug: "notes" }}
        isClosed={false}
        isPrimaryArtifactRoute={false}
        listSearch=""
        mounted
        onShowDiffChange={() => {}}
        route={{ key: "CORE-1", kind: "artifact", slug: "notes" }}
        showDiff={false}
        toolbar={undefined}
      >
        {null}
      </ArtifactRoutePanel>
    </MemoryRouter>
  );
}

test("a document shown in the Artifacts panel is the one its list comes back to, and a hidden panel names none", () => {
  const hidden = render(panel(false));
  expect(takeShownDocument("CORE-1")).toBeUndefined();
  hidden.unmount();
  const shown = render(panel(true));
  expect(takeShownDocument("CORE-1")).toBe("id-notes");
  expect(takeShownDocument("CORE-1")).toBeUndefined();
  shown.unmount();
});
