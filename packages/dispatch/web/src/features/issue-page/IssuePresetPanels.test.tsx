import { beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { answerRequests } from "../../__tests__/network";
import {
  answerTextReadsWithTheSeededText,
  artifact,
  documentSurfaceHandlers,
} from "../../__tests__/proof-document";
import { api } from "../../api/client";
import type { Artifact } from "../../api/types";
import { DocumentRuntime } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { issue } from "../margin/margin-fixture";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import { node } from "./composer-fixture";
import { DocumentStages, useDocumentStage } from "./document-stage";
import { FocusedNodeProvider } from "./focused-node";
import { useOutlineEditing } from "./IssuePresetPanels";
import { IssueTree } from "./IssueTree";
import { publishedTree } from "./projection-fixture";
import type { PageIssue } from "./slot-props";
import { ViewStage } from "./slots/stage";

const whole: Artifact = {
  ...artifact,
  versions: [1, 2, 3].map((number) => ({
    authors: [],
    created_at: "2026-09-09T00:00:00Z",
    named: false,
    number,
    summary: null,
  })),
};
const brief: PageIssue = {
  ...issue,
  artifacts: [
    {
      ...artifact,
      version_count: 3,
      versions: [{ created_at: "2026-09-09T00:00:00Z", named: false, number: 3, summary: null }],
    },
  ],
};

answerTextReadsWithTheSeededText();
beforeEach(() => answerRequests(...documentSurfaceHandlers()));

function EditingRow() {
  const { onEditing, panels } = useOutlineEditing(brief);
  const stage = useDocumentStage(artifact.id);
  return (
    <>
      <section data-node-row="" tabIndex={-1}>
        <button type="button" onClick={() => onEditing(artifact.id)}>
          Edit row
        </button>
        <div ref={stage} />
      </section>
      {panels}
    </>
  );
}

const row = node({ id: "spec#b-r1", type: "plan_task", text: "Edit this task." });
const root = node({ id: "CORE-1", type: "issue", children: [row] });
const artifacts = new Map([[artifact.slug, artifact]]);

function EditingTree() {
  useKeymapScope("issue");
  const { onEditing, panels } = useOutlineEditing(brief);
  return (
    <>
      <IssueTree
        artifacts={artifacts}
        context={new Set()}
        filtering={false}
        focusReveal={false}
        holdsEscape={false}
        isClosed={false}
        onEditing={onEditing}
        published={publishedTree(root)}
        reveal={undefined}
        root={root}
        rootRow
      />
      {panels}
    </>
  );
}

function renderEditing(realRow = false) {
  const fake = fakeDocumentRuntime({ text: "The document is editable." });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={fake.runtime}>
          <KeymapProvider>
            <MarginProvider>
              <FocusedNodeProvider>
                <DocumentStages>
                  <ViewStage>{realRow ? <EditingTree /> : <EditingRow />}</ViewStage>
                </DocumentStages>
              </FocusedNodeProvider>
            </MarginProvider>
          </KeymapProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { client, fake, view };
}

test("opening a row reads its whole document once, draws the editor on the row's stage, and never reads the whole issue", async () => {
  const getArtifact = spyOn(api, "getArtifact").mockResolvedValue(whole);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const user = userEvent.setup();
  const { client, fake, view } = renderEditing();
  try {
    expect(getArtifact).not.toHaveBeenCalled();
    await user.click(view.getByRole("button", { name: "Edit row" }));
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    await act(async () => {
      fake.admit(false);
      fake.sync();
    });
    await waitFor(() =>
      expect(view.getByRole("textbox", { name: "Document editor" })).toHaveTextContent(
        "The document is editable."
      )
    );
    expect(
      client
        .getQueryData<Artifact>(["artifact", artifact.id])
        ?.versions?.map((version) => version.number)
    ).toEqual([1, 2, 3]);
    expect(getArtifact).toHaveBeenCalledTimes(1);
    expect(getIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
    getArtifact.mockRestore();
    getIssue.mockRestore();
  }
});

test("a failed row document read offers Retry on its stage, keeps its focus through another failure, and opens the editor after recovery", async () => {
  const getArtifact = spyOn(api, "getArtifact").mockRejectedValue(
    new Error("document unavailable")
  );
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const user = userEvent.setup();
  const { client, fake, view } = renderEditing();
  try {
    await user.click(view.getByRole("button", { name: "Edit row" }));
    const retry = await view.findByRole("button", { name: "Retry" }, { timeout: 2_000 });
    expect(retry.closest("[data-node-row]")).not.toBeNull();
    expect(retry).toHaveFocus();
    const firstAlert = view.getByRole("alert");
    expect(fake.connections).toHaveLength(0);
    const again = Promise.withResolvers<Artifact>();
    getArtifact.mockReturnValue(again.promise);
    await user.keyboard("{Enter}{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));
    expect(retry).not.toBeDisabled();
    expect(retry).toHaveFocus();
    expect(view.getByRole("alert")).toBe(firstAlert);
    expect(getArtifact).toHaveBeenCalledTimes(2);
    await act(async () => again.reject(new Error("still unavailable")));
    await waitFor(() => expect(retry).not.toHaveAttribute("aria-busy"));
    expect(view.getByRole("alert")).not.toBe(firstAlert);
    expect(retry).toHaveFocus();
    getArtifact.mockResolvedValue(whole);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    await act(async () => {
      fake.admit(false);
      fake.sync();
    });
    await waitFor(() =>
      expect(view.getByRole("textbox", { name: "Document editor" })).toHaveTextContent(
        "The document is editable."
      )
    );
    expect(view.queryByRole("alert")).toBeNull();
    expect(view.queryByRole("button", { name: "Retry" })).toBeNull();
    expect(getArtifact).toHaveBeenCalledTimes(3);
    expect(getIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
    getArtifact.mockRestore();
    getIssue.mockRestore();
  }
});

test("Enter on a real outline row keeps its pending edit while the document's Retry is pressed by keyboard", async () => {
  const getArtifact = spyOn(api, "getArtifact").mockRejectedValue(
    new Error("document unavailable")
  );
  const user = userEvent.setup();
  const { client, fake, view } = renderEditing(true);
  try {
    const task = view.container.querySelector<HTMLElement>('[data-node-id="spec#b-r1"]');
    if (task === null) throw new Error("the outline drew no task row");
    await act(async () => task.focus());
    await user.keyboard("{Enter}");
    const retry = await view.findByRole("button", { name: "Retry" }, { timeout: 2_000 });
    expect(task.contains(retry)).toBe(true);
    expect(retry).toHaveFocus();
    const answer = Promise.withResolvers<Artifact>();
    getArtifact.mockReturnValue(answer.promise);
    await user.keyboard("{Enter}{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));
    expect(getArtifact).toHaveBeenCalledTimes(2);
    expect(task.contains(retry)).toBe(true);
    expect(retry).toHaveFocus();
    await act(async () => answer.resolve(whole));
    await waitFor(() => expect(fake.connections).toHaveLength(1));
    expect(view.queryByRole("button", { name: "Retry" })).toBeNull();
    expect(task.querySelector("[data-editor-box]")).not.toBeNull();
  } finally {
    view.unmount();
    client.clear();
    getArtifact.mockRestore();
  }
});
