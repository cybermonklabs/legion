import { beforeAll, expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { whoami } from "../../__tests__/fake-answers/auth";
import { realClock } from "../../__tests__/fake-clock";
import { failTransport, received, serve } from "../../__tests__/fake-server";
import { graphNode } from "../../__tests__/graph-fixture";
import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { emptyPage } from "../../__tests__/network";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import type { Version } from "../../api/types";
import { type DocumentFixture, documentRead } from "../artifacts/artifact-fixture";
import { DocumentPage } from "../document/DocumentPage";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { referencesRead } from "../refs/reference-fixture";
import { NameVersionDialog } from "./NameVersionDialog";
import { DocumentRuntime } from "./runtime";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const documentFixture: DocumentFixture = {
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: null,
  kind: "doc",
  name: "Design notes",
  primary: false,
  project: "CORE",
  ref_key: "CORE/design-notes",
  session_id: null,
  slug: "design-notes",
  unsettled: null,
  versions: [
    {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-09-10T00:00:00Z",
      named: false,
      number: 1,
      summary: null,
    },
  ],
};

function renderDocumentPage() {
  const read = documentRead(documentFixture);
  const versions: Version[] = [...documentFixture.versions];
  serve("get", "/auth/whoami", whoami({ login: "alice" }));
  serve(
    "get",
    "/api/v2/projects/{key}/artifacts",
    { items: [read], limit: 50, offset: 0, total: 1 },
    { when: ({ query }) => query.slug === "design-notes" }
  );
  serve("get", "/api/v2/artifacts/{id}", ({ query }) => {
    const include = [query.include ?? []].flat().flatMap((value) => value.split(","));
    return {
      ...read,
      ...(include.includes("blocks") ? { blocks: [] } : {}),
      ...(include.includes("text")
        ? {
            markdown: "# Design notes",
            token: "sha256:design-notes",
            unsettled: false,
            version: 1,
          }
        : {}),
    };
  });
  serve("get", "/api/v2/artifacts/{id}/versions", () => ({
    items: versions,
    limit: 50,
    offset: 0,
    total: versions.length,
  }));
  serve("get", "/api/v2/artifacts/{id}/versions/{number}", ({ params }) => {
    const matched = versions.find((item) => String(item.number) === params.number);
    return {
      authors: matched?.authors ?? [{ id: "alice", kind: "user" }],
      created_at: matched?.created_at ?? "2026-09-10T00:00:00Z",
      markdown: "# Design notes",
      named: matched?.named ?? false,
      number: Number(params.number),
      summary: matched?.summary ?? null,
    };
  });
  serve("get", "/api/v2/artifacts/{id}/asks", emptyPage);
  serve("get", "/api/v2/artifacts/{id}/subscribers", emptyPage);
  serve(
    "get",
    "/api/v2/references",
    referencesRead(graphNode({ id: "artifact-1", kind: "artifact" }))
  );
  serve("post", "/api/v2/artifacts/{id}/versions", ({ body }) => {
    const created: Version = {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-09-10T01:00:00Z",
      named: true,
      number: versions.length + 1,
      summary: body.summary ?? null,
    };
    versions.push(created);
    return created;
  });

  const runtime = fakeDocumentRuntime({ text: "# Design notes" });
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter initialEntries={["/projects/CORE/documents/design-notes"]}>
      <QueryClientProvider client={queryClient}>
        <DocumentRuntime.Provider value={runtime.runtime}>
          <MarginProvider>
            <Routes>
              <Route element={<DocumentPage />} path="/projects/:key/documents/:slug" />
            </Routes>
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, view };
}

test("renders nothing when closed", () => {
  const view = render(
    <NameVersionDialog
      error={null}
      onClose={() => {}}
      onSave={() => {}}
      open={false}
      saving={false}
    />
  );
  try {
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});
test("Save is disabled until the input is non-empty", async () => {
  const user = userEvent.setup();
  const view = render(
    <NameVersionDialog error={null} onClose={() => {}} onSave={() => {}} open saving={false} />
  );
  try {
    const save = screen.getByRole("button", { name: "Save" }) as HTMLButtonElement;
    const input = screen.getByLabelText("What changed?");
    expect(save.disabled).toBe(true);

    await user.click(input);
    await user.paste("   ");
    expect(save.disabled).toBe(true);

    await user.clear(input);
    await user.click(input);
    await user.paste("Tightened the intro");
    expect(save.disabled).toBe(false);
  } finally {
    view.unmount();
  }
});

test("Enter submits the trimmed summary", async () => {
  const user = userEvent.setup();
  const { queryClient, view } = renderDocumentPage();
  try {
    await user.click(await screen.findByRole("button", { name: "Name version" }));
    const dialog = screen.getByRole("dialog", { name: "Name this version" });
    const input = within(dialog).getByLabelText("What changed?");
    await user.click(input);
    await user.paste("  Tightened the intro  ");
    await user.keyboard("{Enter}");

    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Name this version" })).not.toBeInTheDocument()
    );
    expect(
      await screen.findByRole("button", { name: /Version 2 — Tightened the intro/ })
    ).toBeTruthy();
    expect(received({ method: "post", route: "/api/v2/artifacts/{id}/versions" })).toEqual([
      expect.objectContaining({
        body: { summary: "Tightened the intro" },
        idempotencyKey: expect.any(String),
        params: { id: "artifact-1" },
      }),
    ]);
  } finally {
    view.unmount();
    queryClient.clear();
  }
});

test("Enter does nothing while the input is empty", async () => {
  const user = userEvent.setup();
  const { queryClient, view } = renderDocumentPage();
  try {
    await user.click(await screen.findByRole("button", { name: "Name version" }));
    const dialog = screen.getByRole("dialog", { name: "Name this version" });
    const input = within(dialog).getByLabelText("What changed?");
    await user.click(input);
    await user.keyboard("{Enter}");

    expect(screen.getByRole("dialog", { name: "Name this version" })).toBeTruthy();
    expect(received({ method: "post", route: "/api/v2/artifacts/{id}/versions" })).toEqual([]);
  } finally {
    view.unmount();
    queryClient.clear();
  }
});

// A reader typing Chinese, Japanese or Korean confirms a word with Enter: that Enter is the input
// method's, marked `isComposing`, or sent unmarked with keyCode 229 after the composition's end, as
// Safari sends it (WebKit bug 165004). It saves nothing; a plain Enter after it saves.
test("the Enter that confirms an input method's word saves no version, and a plain Enter saves", async () => {
  const user = userEvent.setup();
  const saved: string[] = [];
  const view = render(
    <NameVersionDialog
      error={null}
      onClose={() => {}}
      onSave={(summary) => saved.push(summary)}
      open
      saving={false}
    />
  );
  try {
    const input = screen.getByLabelText("What changed?");
    await user.click(input);
    await user.paste("Tightened the intro");
    expect(
      pressAsInputMethod(input, "Enter", { beforePlain: () => expect(saved).toEqual([]) })
    ).toEqual({ composing: true, plain: false, safari: true });
    expect(saved).toEqual(["Tightened the intro"]);
  } finally {
    view.unmount();
  }
});

test("Cancel calls onClose", async () => {
  const user = userEvent.setup();
  const { queryClient, view } = renderDocumentPage();
  try {
    await user.click(await screen.findByRole("button", { name: "Name version" }));
    const dialog = screen.getByRole("dialog", { name: "Name this version" });
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));

    expect(screen.queryByRole("dialog", { name: "Name this version" })).not.toBeInTheDocument();
    expect(received({ method: "post", route: "/api/v2/artifacts/{id}/versions" })).toEqual([]);
  } finally {
    view.unmount();
    queryClient.clear();
  }
});

test("a failed save keeps the dialog and the typed summary and shows the error inside it", () => {
  const view = render(
    <NameVersionDialog
      error={new Error("Failed to fetch")}
      onClose={() => {}}
      onSave={() => {}}
      open
      saving={false}
    />
  );
  try {
    expect(within(view.container).getByRole("alert")).toHaveTextContent(
      "Could not name this version"
    );
    expect(
      (within(view.container).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled
    ).toBe(true);
  } finally {
    view.unmount();
  }
});

// A version the reader stopped may have been named: the dialog says so, and that Save is a press
// of its own, rather than a failure it cannot know of.
test("a version the reader stopped says it may have been named, not that it failed", async () => {
  const { queryClient, view } = renderDocumentPage();
  // A held attempt would time out inside `SEND_DEADLINE_MS` and retry, so the transport fails
  // every attempt until the reader stops the late write.
  failTransport("post", "/api/v2/artifacts/{id}/versions", "failed fetch");
  try {
    await screen.findByRole("button", { name: "Name version" });
    jest.useFakeTimers();
    const user = userOnFakeClock();
    await user.click(screen.getByRole("button", { name: "Name version" }));
    const dialog = screen.getByRole("dialog", { name: "Name this version" });
    await user.click(within(dialog).getByLabelText("What changed?"));
    await user.paste("Tightened the intro");
    await user.click(within(dialog).getByRole("button", { name: "Save" }));
    await stopTheLateWrite(queryClient);

    expect(within(dialog).getByRole("alert").textContent).toBe(
      "Dispatch has not confirmed the new version: it may have been made. Saving it again names a new version."
    );
  } finally {
    view.unmount();
    queryClient.clear();
    realClock();
  }
});
