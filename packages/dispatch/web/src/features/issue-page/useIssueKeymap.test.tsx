import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation, useNavigationType } from "react-router-dom";

import { api } from "../../api/client";
import type { IssueDetails } from "../../api/types";
import { DESKTOP_WIDTH } from "../margin/margin-fixture";
import { parseIssuePath } from "../refs/page-routes";
import { artifact, issueDetails } from "./decisions-filter/decisions-fixtures";
import { ProvidersSlot } from "./slots/providers";
import { StageSlot } from "./slots/stage";
import { AppProviders, stubReads } from "./slots/stage-fixtures";
import { ViewRowSlot } from "./slots/view-row";

/**
 * The view row's chord of part N (its R4): `t f` opens the Filter menu with the caret in its
 * words box (design part 5).
 * Each case draws the page's own view row, which binds it (`useIssueKeymap.ts`), over the page's
 * own stage, at 1440 px, where the row draws its small controls at its end.
 */

/** The issue's spec and a document of no role, the spec first. */
const ISSUE: IssueDetails = {
  ...issueDetails(),
  artifacts: [artifact("artifact-notes", "notes-md"), artifact("artifact-spec", "spec", true)],
};

/** Where the router is, and how it got there. */
function Where(): ReactNode {
  const { pathname, search } = useLocation();
  return (
    <output data-move={useNavigationType()} data-testid="where">
      {`${pathname}${search}`}
    </output>
  );
}

/** The view row over the stage at the address the router holds, under the page's own
 *  providers. */
function Row(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={ISSUE} route={route}>
      <ViewRowSlot issue={ISSUE} route={route} />
      <StageSlot issue={ISSUE} route={route} />
      <Where />
    </ProvidersSlot>
  );
}

let restore: () => void = () => {};

afterEach(() => restore());

/** The window as happy-dom draws it, whose width every media query of the page is answered
 *  from: the outline's own include a `not all and` that no stub reads (`stubViewport`). */
const testWindow = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

/** The view row over the stage at `address`, at 1440 px, with the focus on the page's body, and
 *  with the asks' read held out until `asks` answers where it is given. */
function drawRow(address: string, asks?: Promise<never[]>): RenderResult {
  const reads = stubReads();
  if (asks !== undefined) spyOn(api, "listIssueAsks").mockReturnValue(asks as never);
  const widthBefore = testWindow.innerWidth;
  testWindow.happyDOM.setViewport({ width: DESKTOP_WIDTH });
  restore = () => {
    testWindow.happyDOM.setViewport({ width: widthBefore });
    for (const read of reads) read.mockRestore();
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter initialEntries={[address]}>
      <AppProviders client={client}>
        <Row />
      </AppProviders>
    </MemoryRouter>
  );
}

test("t f opens the Filter menu with the caret in its words box", async () => {
  const user = userEvent.setup();
  for (const address of ["/issues/CORE-1/conversation", "/issues/CORE-1/spec"]) {
    const view = drawRow(address);
    try {
      await screen.findByRole("button", { name: "Filter" });
      await user.keyboard("tf");
      const menu = await screen.findByRole("dialog", { name: "Filter" });
      await waitFor(() =>
        expect(within(menu).getByRole("searchbox", { name: "Filter" }), address).toHaveFocus()
      );
      // The words narrow the view the reader is on: the chord opens no address of its own.
      expect(screen.getByTestId("where").textContent, address).toBe(address);
      expect(screen.getByTestId("where"), address).toHaveAttribute("data-move", "POP");
      await user.keyboard("ab");
      await waitFor(() =>
        expect(screen.getByTestId("where").textContent, address).toBe(`${address}?q=ab`)
      );
    } finally {
      view.unmount();
      restore();
      restore = () => {};
    }
  }
});

// The view row draws no control until the page's reads have answered (design part 5), so `t f`
// pressed before then finds no Filter control: it opens the menu in the frame in which the row
// draws it, with the caret in its words box, however long the read takes.
test("t f pressed while the row draws no control opens the Filter menu once the row draws it", async () => {
  const user = userEvent.setup();
  const asks = Promise.withResolvers<never[]>();
  const view = drawRow("/issues/CORE-1/spec", asks.promise);
  try {
    expect(
      screen.queryByRole("button", { name: "Filter" }),
      "the row drew a control with a read out"
    ).toBeNull();
    await user.keyboard("tf");
    expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull();
    await act(async () => asks.resolve([]));
    const menu = await screen.findByRole("dialog", { name: "Filter" });
    await waitFor(() =>
      expect(within(menu).getByRole("searchbox", { name: "Filter" })).toHaveFocus()
    );
    expect(screen.getByTestId("where").textContent).toBe("/issues/CORE-1/spec");
  } finally {
    asks.resolve([]);
    view.unmount();
    restore();
    restore = () => {};
  }
});
