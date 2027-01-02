import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render } from "@testing-library/react";
import type { ReactNode } from "react";

import { NoTooltips } from "../issue-page/NoTooltips";
import { ArtifactDropZone, ArtifactUploadRow, useArtifactUpload } from "./ArtifactUpload";

function TestHarness({ refusal }: { readonly refusal: string | null }): ReactNode {
  const upload = useArtifactUpload({ issue: "CORE-1" }, { refusal });
  return (
    <ArtifactDropZone upload={upload}>
      <ArtifactUploadRow upload={upload} />
    </ArtifactDropZone>
  );
}

type Rendered = RenderResult & { queryClient: QueryClient };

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

export function renderHarness({
  onNewIssuePage = false,
  refusal = null,
}: {
  readonly onNewIssuePage?: boolean;
  readonly refusal?: string | null;
} = {}): Rendered {
  const harness = <TestHarness refusal={refusal} />;
  return renderWith(onNewIssuePage ? <NoTooltips>{harness}</NoTooltips> : harness);
}

export const UPLOADED = {
  artifact: {
    created_at: "2026-09-11T00:00:00Z",
    created_by: { id: "alice", kind: "user" as const },
    id: "artifact-1",
    issue_key: "CORE-1",
    kind: "doc" as const,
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
    authors: [{ id: "alice", kind: "user" as const }],
    created_at: "2026-09-11T00:00:00Z",
    named: false,
    number: 2,
    summary: null,
  },
};
