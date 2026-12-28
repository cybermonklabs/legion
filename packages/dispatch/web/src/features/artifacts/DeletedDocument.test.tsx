import { expect, test } from "bun:test";
import { showUnsavedInput } from "@legion/proof-editor/editing-session";
import { discardPendingEdits, readKeptRows } from "@legion/proof-editor/pending-store";
import { savedChangesBy, serverWith, typeInto } from "@legion/proof-editor/testing";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import type { Artifact } from "../../api/types";
import { DeletedDocument } from "./DeletedDocument";

const notes: Artifact = {
  created_at: "2026-11-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "deleted-page-notes",
  issue_key: null,
  kind: "doc",
  name: "Notes",
  primary: false,
  project: "CORE",
  ref_key: "CORE/notes",
  session_id: null,
  slug: "notes",
  versions: [],
};
const deleted: Artifact = {
  ...notes,
  deleted_at: "2026-11-30T10:00:00Z",
  deleted_by: { id: "bob", kind: "user" },
};

function renderPage(page: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const tree = (children: ReactNode) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(page));
  return {
    show: (children: ReactNode) => view.rerender(tree(children)),
    close: () => {
      view.unmount();
      client.clear();
    },
  };
}

function holdRestore(artifactId: string) {
  const response = Promise.withResolvers<Response>();
  const keys: (string | null)[] = [];
  answerRequests(
    http.post(`/api/v1/artifacts/${artifactId}/restores`, ({ request }) => {
      keys.push(request.headers.get("Idempotency-Key"));
      return response.promise;
    })
  );
  return { keys, reply: (answer: Response) => act(async () => response.resolve(answer)) };
}

test("a refused Restore shows the server's text without discarding typed or saved work", async () => {
  const user = userEvent.setup();
  const artifact = { ...deleted, id: "restore-refused-notes" };
  const typed = "text the browser could not save";
  const saved = await savedChangesBy(
    0,
    undefined,
    artifact.id,
    serverWith("the server's copy", 100),
    (doc) => typeInto(doc, " a note saved by this browser")
  );
  showUnsavedInput(artifact.id, [{ from: 1, text: typed, to: 1 }]);
  const restore = holdRestore(artifact.id);
  const view = renderPage(<DeletedDocument artifact={artifact} />);

  try {
    const page = screen.getByRole("region", { name: "Notes" });
    const unsaved = within(page).getByRole("region", { name: "Edits not saved" });
    const kept = await within(page).findByRole("region", { name: "Unsent edits" });
    const button = within(page).getByRole("button", { name: "Restore" });
    await user.click(button);
    await waitFor(() => expect(restore.keys).toEqual([expect.stringMatching(/\S/)]));
    const refusal = "CORE is outside the document restoration window.";
    await restore.reply(
      Response.json({ code: "RESTORE_NOT_AVAILABLE", error: refusal }, { status: 409 })
    );

    expect(await within(page).findByText(refusal, { selector: "[role=alert]" })).toBeVisible();
    expect(button).toHaveFocus();
    expect(within(unsaved).getByText(typed)).not.toBeNull();
    expect(within(kept).getByRole("button", { name: "Copy text" })).not.toBeNull();
    expect(
      (await readKeptRows(artifact.id, "alice")).map(({ key, update }) => ({ key, update }))
    ).toEqual(saved);

    view.show(
      <DeletedDocument artifact={{ ...deleted, id: "other-deleted-doc", name: "Other" }} />
    );
    const other = screen.getByRole("region", { name: "Other" });
    expect(within(other).queryByRole("alert")).toBeNull();
    expect(within(other).getByRole("button", { name: "Restore" })).not.toBeNull();
  } finally {
    view.close();
    await discardPendingEdits(saved.map(({ key }) => key));
  }
});
