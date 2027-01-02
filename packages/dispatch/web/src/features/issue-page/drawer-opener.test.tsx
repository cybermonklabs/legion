import { expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { DESKTOP_WIDTH, issue, OVERLAY_WIDTH, stubViewport } from "../margin/margin-fixture";
import { buildIssuePath } from "../refs/page-routes";
import { DetailsDrawerShell, detailsDrawerClient } from "./details-drawer-fixture";
import { IssueIdentityRow } from "./IssueIdentityRow";

function Head(): ReactNode {
  return (
    <>
      <IssueIdentityRow
        actions={[]}
        ancestors={[]}
        issueKey={issue.key}
        note={null}
        project={issue.project}
        title={issue.title}
        titleGone={false}
      />
      <button type="button">Edit title</button>
    </>
  );
}

function renderHead(docked: boolean): RenderResult {
  return render(
    <MemoryRouter initialEntries={[buildIssuePath({ key: issue.key, kind: "issue" })]}>
      <QueryClientProvider client={detailsDrawerClient()}>
        <DetailsDrawerShell docked={docked}>
          <Head />
        </DetailsDrawerShell>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function hiddenTakesNoFocus(): () => void {
  const focus = HTMLElement.prototype.focus;
  const spy = spyOn(HTMLElement.prototype, "focus").mockImplementation(function (
    this: HTMLElement,
    options?: FocusOptions
  ) {
    if (this.closest("[hidden]") === null) focus.call(this, options);
  });
  return () => spy.mockRestore();
}
const PLACES = [
  ["over the page", OVERLAY_WIDTH, false],
  ["docked", DESKTOP_WIDTH, true],
] as const;

test.each(PLACES)(
  "Close after a mouse press on the Details control (%s) gives the focus to that control",
  async (_, width, docked) => {
    const user = userEvent.setup();
    const restoreMatchMedia = stubViewport(width);
    const restoreFocus = hiddenTakesNoFocus();
    const view = renderHead(docked);
    try {
      const details = await screen.findByTestId("desktop-margin-shell");
      const control = screen.getByTestId("issue-details-control");
      if (!details.hasAttribute("hidden")) await user.click(control);
      expect(details.hasAttribute("hidden"), "the setup did not shut Details").toBe(true);
      const editTitle = screen.getByRole("button", { name: "Edit title" });
      act(() => editTitle.focus());

      await user.click(control);
      expect(details.hasAttribute("hidden"), "the Details control opened no Details").toBe(false);
      expect(document.activeElement, "the mouse press took the focus off Edit title").toBe(
        editTitle
      );
      act(() => screen.getByTestId("details-close").focus());
      await user.keyboard("{Enter}");

      expect(details.hasAttribute("hidden"), "Enter on Close left Details open").toBe(true);
      expect(
        document.activeElement,
        "Close gave the focus to the button focused before the press, not to the Details control"
      ).toBe(control);
    } finally {
      view.unmount();
      restoreFocus();
      restoreMatchMedia();
    }
  }
);

test.each(PLACES)(
  "Close after Enter on the Details control (%s) gives the focus to that control",
  async (_, width, docked) => {
    const user = userEvent.setup();
    const restoreMatchMedia = stubViewport(width);
    const restoreFocus = hiddenTakesNoFocus();
    const view = renderHead(docked);
    try {
      const details = await screen.findByTestId("desktop-margin-shell");
      const control = screen.getByTestId("issue-details-control");
      if (!details.hasAttribute("hidden")) await user.click(control);
      expect(details.hasAttribute("hidden"), "the setup did not shut Details").toBe(true);

      act(() => control.focus());
      await user.keyboard("{Enter}");
      expect(details.hasAttribute("hidden"), "Enter on the Details control opened no Details").toBe(
        false
      );
      expect(document.activeElement, "Enter on the Details control moved the focus").toBe(control);
      act(() => screen.getByTestId("details-close").focus());
      await user.keyboard("{Enter}");

      expect(details.hasAttribute("hidden"), "Enter on Close left Details open").toBe(true);
      expect(document.activeElement, "Close did not give the focus to the Details control").toBe(
        control
      );
    } finally {
      view.unmount();
      restoreFocus();
      restoreMatchMedia();
    }
  }
);
