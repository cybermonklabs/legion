import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { fakeDocumentRuntime } from "../../../__tests__/document-runtime";
import { artifact, createQueryClient } from "../../../__tests__/proof-document";
import type { AuthenticatedUser } from "../../../api/types";
import type { MarginOwner } from "../../margin/useMarginItems";
import { DocumentRuntime } from "../runtime";
import { DocumentVersionPanel } from "./DocumentVersionPanel";

const issue = { kind: "issue", key: "CORE-1" } satisfies MarginOwner;
const project = {
  artifactId: artifact.id,
  kind: "document",
  project: "CORE",
  slug: "deployment-plan",
} satisfies MarginOwner;
const props = {
  artifact,
  asks: [],
  highlight: undefined,
  liveMarkdown: "Current words",
  owner: issue,
  showDiff: false,
  version: 2,
  versionMarkdown: undefined,
  versions: [],
};

test.each([
  { owner: project, primary: false, path: "/projects/CORE/documents/deployment-plan" },
  { owner: issue, primary: true, path: "/issues/CORE-1/spec" },
  { owner: issue, primary: false, path: "/issues/CORE-1/artifacts/spec" },
])("N13: a missing version links back to $path", ({ owner, primary, path }) => {
  render(
    <MemoryRouter>
      <DocumentVersionPanel {...props} artifact={{ ...artifact, primary }} isError owner={owner} />
    </MemoryRouter>
  );

  const version = within(screen.getByRole("region", { name: "Document version 2" }));
  expect(version.getByText("No version 2 of spec.md.")).toBeVisible();
  expect(version.getByRole("link", { name: "View current version" })).toHaveAttribute("href", path);
});

test("N14: the version loads, shows the diff, or renders the saved text", async () => {
  const queryClient = createQueryClient();
  const runtime = fakeDocumentRuntime().runtime;
  const saved = "Saved words";
  queryClient.setQueryData<AuthenticatedUser>(["whoami"], {
    event_head: "7",
    kind: "user",
    login: "alice",
  });
  queryClient.setQueryData(["artifact", artifact.id, "version", props.version], {
    markdown: saved,
    markdown_tree: {
      type: "doc",
      content: [{ type: "paragraph", content: [{ type: "text", text: saved }] }],
    },
  });
  const view = (versionMarkdown: string | undefined, showDiff: boolean) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <DocumentRuntime.Provider value={runtime}>
          <DocumentVersionPanel {...props} showDiff={showDiff} versionMarkdown={versionMarkdown} />
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const { rerender } = render(view(undefined, false));
  expect(screen.getByText("Loading version…")).toBeVisible();
  expect(screen.queryByTestId("version-view")).not.toBeInTheDocument();

  rerender(view(saved, true));
  expect(screen.getByTestId("change-view")).toHaveTextContent("Current");
  expect(screen.getByTestId("change-view")).toHaveTextContent("Saved");
  expect(screen.queryByTestId("version-view")).not.toBeInTheDocument();

  rerender(view(saved, false));
  expect(await within(screen.getByTestId("version-view")).findByText(saved)).toBeVisible();
  expect(screen.queryByTestId("change-view")).not.toBeInTheDocument();
});
