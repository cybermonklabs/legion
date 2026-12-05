import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render } from "@testing-library/react";
import type { ReactNode } from "react";

import type { ArtifactUploadV2 } from "../../api/types";
import { ArtifactDropZone, ArtifactUploadRow, useArtifactUpload } from "./ArtifactUpload";

// The upload row `ArtifactUpload.test.tsx` and `ArtifactUpload.stopped.test.tsx` both render,
// and what Dispatch answers their uploads.

function TestHarness(): ReactNode {
  const upload = useArtifactUpload({ issue: "CORE-1" });
  return (
    <ArtifactDropZone upload={upload}>
      <ArtifactUploadRow upload={upload} />
    </ArtifactDropZone>
  );
}

/** What a render hands a case: the render's own result, and the query client its ui is under.
 *  Written out, since the type a spread of the result infers names `pretty-format`, which this
 *  package does not depend on, so the declarations could not be written (TS2742). */
type Rendered = RenderResult & { queryClient: QueryClient };

/** `ui` under a query client of its own, which the cases that stop a late write reach through
 *  the returned `queryClient` as the shell's indicator does. */
export function renderWith(ui: ReactNode): Rendered {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return {
    ...render(<QueryClientProvider client={queryClient}>{ui}</QueryClientProvider>),
    queryClient,
  };
}

export function renderHarness(): Rendered {
  return renderWith(<TestHarness />);
}

/** What Dispatch answers both files' uploads, whose own fields none of them reads: the row the
 *  upload leaves and the version it wrote (`ArtifactUploadV2`). */
export const UPLOADED: ArtifactUploadV2 = {
  artifact: {
    created_at: "2026-09-11T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-1",
    issue_key: "CORE-1",
    kind: "doc",
    latest_version: 2,
    latest_version_at: "2026-09-11T00:00:00Z",
    latest_version_size: null,
    name: "notes.md",
    primary: false,
    project: "CORE",
    ref_key: "CORE-1/notes-md",
    session_id: null,
    slug: "notes-md",
    unsettled: null,
    version_count: 2,
  },
  version: {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-11T00:00:00Z",
    named: false,
    number: 2,
    summary: null,
  },
};
