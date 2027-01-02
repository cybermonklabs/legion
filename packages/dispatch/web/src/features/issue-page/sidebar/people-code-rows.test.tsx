import { expect, spyOn, test } from "bun:test";
import { act, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { api } from "../../../api/client";
import type { ArchitectureSource, IssueDetails } from "../../../api/types";
import { settleFocus } from "../issue-fixtures";
import { PROPERTY_LABELS } from "../property-labels";
import { drawnRow, issue, readFailure, renderDetails, stubIssueApi } from "./lists-fixture";

test("Collaborators' control is named with its row before it has counted", async () => {
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    const row = await drawnRow(PROPERTY_LABELS.collaborators);
    expect(within(row).getByRole("button")).toHaveAccessibleName("Collaborators Count them");
  } finally {
    unmount();
    restore();
  }
});

test.each([
  ["its parent", { "CORE-9": { parent: null, repo: "acme/web" } }, "from CORE-9"],
  [
    "the nearest issue above it that names one",
    { "CORE-8": { parent: null, repo: "acme/web" }, "CORE-9": { parent: "CORE-8", repo: null } },
    "from CORE-8",
  ],
  ["no issue above it", {}, "from the project"],
] as const)(
  "a repository inherited from %s says where it comes from",
  async (_case, above: Readonly<Record<string, Pick<IssueDetails, "parent" | "repo">>>, words) => {
    const child: IssueDetails = {
      ...issue,
      parent: Object.keys(above).length === 0 ? null : "CORE-9",
      repo: null,
      resolved_repo: "acme/web",
    };
    const { getIssue, restore } = stubIssueApi(child);
    getIssue.mockImplementation(async (key) => {
      const read = above[key];
      return read === undefined ? child : { ...issue, ...read, key, resolved_repo: "acme/web" };
    });
    const { unmount } = renderDetails();

    try {
      const row = await drawnRow(PROPERTY_LABELS.repository);
      await waitFor(() =>
        expect(
          row.querySelector("dd"),
          "the repository does not say where it comes from"
        ).toHaveTextContent(words)
      );
      expect(row).not.toHaveTextContent("inherited or the project's default");
    } finally {
      unmount();
      restore();
    }
  }
);

test("Components, with no architecture source, offers Add one in Settings, a link to the sources in Settings", async () => {
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    const row = await drawnRow(PROPERTY_LABELS.components);
    const add = await within(row).findByRole("link", { name: "Add one in Settings" });
    expect(add).toHaveAttribute("href", "/settings#architecture-sources-heading");
  } finally {
    unmount();
    restore();
  }
});

test("Components says a failed read of the architecture sources with its Retry, which reads them again and hands its focus on in the row", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const answered = Promise.withResolvers<ArchitectureSource[]>();
  const sources = spyOn(api, "listProjectArchitectureSources")
    .mockRejectedValueOnce(readFailure())
    .mockImplementationOnce(() => answered.promise);
  const { unmount } = renderDetails();

  try {
    const row = await drawnRow(PROPERTY_LABELS.components);
    const retry = await within(row).findByRole("button", { name: "Retry" });
    expect(within(row).getByRole("alert")).toHaveTextContent(/architecture sources/u);

    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(sources).toHaveBeenCalledTimes(2));
    await act(async () => answered.resolve([]));
    const add = await within(row).findByRole("link", { name: "Add one in Settings" });
    expect(
      within(row).queryByRole("alert"),
      "the sources answered, but Components still says they failed"
    ).toBeNull();
    await settleFocus();
    expect(document.activeElement, "the sources answered, and the focus left the row").toBe(add);
  } finally {
    unmount();
    sources.mockRestore();
    restore();
  }
});
