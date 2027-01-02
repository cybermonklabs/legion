import { expect, spyOn, test } from "bun:test";
import { act, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { emulateChromiumFocusFixup } from "../../../__tests__/chromium-focus-fixup";
import { api } from "../../../api/client";
import type { IssueDetails, ReferenceTargets } from "../../../api/types";
import { blockedByControlName } from "../details-names";
import { settleFocus } from "../issue-fixtures";
import { CONTROL_LABELS } from "../page-words";
import { PROPERTY_LABELS } from "../property-labels";
import {
  detailsRow,
  issue,
  issueLinkName,
  readFailure,
  renderDetails,
  stubIssueApi,
  TITLES_NOT_LOADED,
  TITLES_RETRY,
} from "./lists-fixture";

const closedIssue: IssueDetails = { ...issue, closed_at: "2026-09-10T00:00:00Z", status: "done" };

const rowOf = (label: string) => within(detailsRow(label));

const FAILED_TITLE_ROWS: readonly (readonly [string, IssueDetails])[] = [
  [PROPERTY_LABELS.parent, { ...issue, parent: "CORE-2" }],
  [PROPERTY_LABELS.blocked_by, { ...issue, blocked_by: ["CORE-3"], needs: ["CORE-3"] }],
  [PROPERTY_LABELS.blocks, { ...issue, blocks: ["CORE-5"] }],
];

test.each(FAILED_TITLE_ROWS)(
  "a title read that fails is said in %s, the row whose title failed, with its Retry",
  async (label, details) => {
    const { restore } = stubIssueApi(details);
    const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(readFailure());
    const { unmount } = renderDetails();

    try {
      await waitFor(() => expect(titles).toHaveBeenCalledTimes(1));
      const line = await rowOf(label).findByRole("alert");
      expect(line).toHaveTextContent(TITLES_NOT_LOADED);
      expect(rowOf(label).getByRole("button", { name: TITLES_RETRY })).toBeInTheDocument();
      for (const other of [
        PROPERTY_LABELS.parent,
        PROPERTY_LABELS.blocked_by,
        PROPERTY_LABELS.blocks,
      ].filter((row) => row !== label)) {
        expect(
          rowOf(other).queryByRole("alert"),
          `${other} says the titles of ${label} failed`
        ).toBeNull();
      }
    } finally {
      unmount();
      titles.mockRestore();
      restore();
    }
  }
);

test("a title read that fails is said in Parent, Blocked by and Blocks, each with its own Retry", async () => {
  const { restore } = stubIssueApi({
    ...issue,
    blocked_by: ["CORE-3"],
    blocks: ["CORE-5"],
    needs: ["CORE-3"],
    parent: "CORE-2",
  });
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(readFailure());
  const { unmount } = renderDetails();

  try {
    await waitFor(() => expect(titles).toHaveBeenCalledTimes(1));
    const retries = [];
    for (const label of [
      PROPERTY_LABELS.parent,
      PROPERTY_LABELS.blocked_by,
      PROPERTY_LABELS.blocks,
    ]) {
      expect(await rowOf(label).findByRole("alert"), `${label} says nothing`).toHaveTextContent(
        TITLES_NOT_LOADED
      );
      retries.push(rowOf(label).getByRole("button", { name: TITLES_RETRY }));
    }
    expect(new Set(retries).size, "the rows share one Retry").toBe(3);
  } finally {
    unmount();
    titles.mockRestore();
    restore();
  }
});

test("a read that failed on its first load keeps its Retry, with the focus, while the read is out, and hands the focus on in its row once it answers", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi({ ...issue, blocked_by: ["CORE-3"], needs: ["CORE-3"] });
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(readFailure());
  const { unmount } = renderDetails();
  const stopBlurring = emulateChromiumFocusFixup();
  const blockedBy = () => rowOf(PROPERTY_LABELS.blocked_by);

  try {
    const retry = await waitFor(() => blockedBy().getByRole("button", { name: TITLES_RETRY }));
    const held = Promise.withResolvers<ReferenceTargets>();
    titles.mockImplementationOnce(() => held.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(titles).toHaveBeenCalledTimes(2));
    await waitFor(() => {
      expect(
        retry,
        "the line and its Retry went while the titles Retry read again are out"
      ).toBeInTheDocument();
      expect(retry, "Retry takes a press while the titles it read again are out").toHaveAttribute(
        "aria-disabled",
        "true"
      );
    });
    expect(
      document.activeElement,
      "Retry lost the focus while the titles it read again are out"
    ).toBe(retry);
    await act(async () => held.resolve({ targets: [] }));
    await waitFor(() =>
      expect(
        blockedBy().queryByRole("alert"),
        "the titles answered, but Blocked by still says they failed"
      ).toBeNull()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the titles answered, and the focus fell to the page rather than to the row's control"
    ).toBe(blockedBy().getByRole("button", { name: blockedByControlName("CORE-1", 1) }));
  } finally {
    stopBlurring();
    unmount();
    titles.mockRestore();
    restore();
  }
});

test("while the Blocked by editor is open, the titles' Retry hands its focus to the first issue the row waits on", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi({ ...issue, blocked_by: ["CORE-3"], needs: ["CORE-3"] });
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(readFailure());
  const answered = Promise.withResolvers<ReferenceTargets>();
  const { unmount } = renderDetails();
  const blockedBy = () => rowOf(PROPERTY_LABELS.blocked_by);

  try {
    const retry = await waitFor(() => blockedBy().getByRole("button", { name: TITLES_RETRY }));
    await user.click(blockedBy().getByRole("button", { name: blockedByControlName("CORE-1", 1) }));
    await blockedBy().findByRole("textbox", { name: "Issues CORE-1 waits on" });

    titles.mockImplementationOnce(() => answered.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(titles).toHaveBeenCalledTimes(2));
    await act(async () => answered.resolve({ targets: [] }));
    await waitFor(() =>
      expect(
        blockedBy().queryByRole("alert"),
        "the titles answered, but Blocked by still says they failed"
      ).toBeNull()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the titles answered with the editor open, and the focus went elsewhere than the first issue the row waits on"
    ).toBe(blockedBy().getByRole("link", { name: issueLinkName("CORE-3") }));
  } finally {
    unmount();
    titles.mockRestore();
    restore();
  }
});

test("on a closed issue, the titles' Retry hands its focus to the first issue the row waits on", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi({ ...closedIssue, blocked_by: ["CORE-3"], needs: ["CORE-3"] });
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(readFailure());
  const answered = Promise.withResolvers<ReferenceTargets>();
  const { unmount } = renderDetails();
  const blockedBy = () => rowOf(PROPERTY_LABELS.blocked_by);

  try {
    const retry = await waitFor(() => blockedBy().getByRole("button", { name: TITLES_RETRY }));
    expect(
      blockedBy().queryByRole("button", { name: blockedByControlName("CORE-1", 1) }),
      "a closed issue's Blocked by draws its control"
    ).toBeNull();

    titles.mockImplementationOnce(() => answered.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(titles).toHaveBeenCalledTimes(2));
    await act(async () => answered.resolve({ targets: [] }));
    await waitFor(() =>
      expect(
        blockedBy().queryByRole("alert"),
        "the titles answered, but Blocked by still says they failed"
      ).toBeNull()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the titles answered on a closed issue, and the focus fell to the page rather than to the first issue the row waits on"
    ).toBe(blockedBy().getByRole("link", { name: issueLinkName("CORE-3") }));
  } finally {
    unmount();
    titles.mockRestore();
    restore();
  }
});

test("Parent's titles Retry hands its focus to the row's Edit once the titles answer", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi({ ...issue, parent: "CORE-2" });
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(readFailure());
  const answered = Promise.withResolvers<ReferenceTargets>();
  const { unmount } = renderDetails();
  const parent = () => rowOf(PROPERTY_LABELS.parent);

  try {
    const retry = await waitFor(() => parent().getByRole("button", { name: TITLES_RETRY }));
    titles.mockImplementationOnce(() => answered.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(titles).toHaveBeenCalledTimes(2));
    await act(async () => answered.resolve({ targets: [] }));
    await waitFor(() =>
      expect(
        parent().queryByRole("alert"),
        "the titles answered, but Parent still says they failed"
      ).toBeNull()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the titles answered, and the focus left the Parent row whose Retry held it"
    ).toBe(parent().getByRole("button", { name: CONTROL_LABELS.edit_parent }));
  } finally {
    unmount();
    titles.mockRestore();
    restore();
  }
});
