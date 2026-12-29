import { afterEach, expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import type { IssueDetails } from "../../api/types";
import { KEY } from "../decision-card/decision-fixture";
import { parseIssuePath } from "../refs/page-routes";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { dialogOpen } from "../shell/useDialog";
import { OutlineSheet } from "./contents-frame";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import { presetPath } from "./issue-address";
import { CONTROL_LABELS } from "./page-words";
import { AppProviders, stubReads } from "./slots/stage-fixtures";

function Harness({ issue, pageKey }: { issue: IssueDetails; pageKey: () => void }): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  useKeymapScope("issue");
  useKeymap("issue", [
    {
      effect: "moves nothing",
      id: "contents.sheet.page-key",
      keys: "g",
      label: "A key of the page",
      palette: false,
      run: pageKey,
    },
  ]);
  return <OutlineSheet slot={{ issue, route }} />;
}

function drawSheet(pageKey: () => void = () => undefined) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads = stubReads();
  const view = render(
    <MemoryRouter initialEntries={[presetPath(KEY, "conversation")]}>
      <AppProviders client={client}>
        <Harness issue={issueDetails()} pageKey={pageKey} />
      </AppProviders>
    </MemoryRouter>
  );
  return {
    done: () => {
      view.unmount();
      for (const read of reads) read.mockRestore();
    },
    view,
  };
}

const outlineButton = () => screen.getByRole("button", { name: CONTROL_LABELS.outline });
const sheet = () => screen.queryByTestId("issue-outline-sheet");

afterEach(() => {
  expect(dialogOpen(), "a sheet of an earlier test is still in the register").toBe(false);
});

test("the Contents sheet takes the focus to Close and gives it back to Outline", async () => {
  const user = userEvent.setup();
  const drawn = drawSheet();
  try {
    const opener = outlineButton();
    await user.click(opener);

    const open = await screen.findByTestId("issue-outline-sheet");
    const close = within(open).getByRole("button", { name: CONTROL_LABELS.close });
    await waitFor(() => expect(close).toHaveFocus());

    await user.click(close);
    await waitFor(() => expect(sheet()).toBeNull());
    expect(opener).toHaveFocus();
  } finally {
    drawn.done();
  }
});

test("Escape closes the Contents sheet and gives the focus back to Outline", async () => {
  const user = userEvent.setup();
  const drawn = drawSheet();
  try {
    const opener = outlineButton();
    await user.click(opener);
    await screen.findByTestId("issue-outline-sheet");

    await user.keyboard("{Escape}");
    await waitFor(() => expect(sheet()).toBeNull());
    expect(opener).toHaveFocus();
  } finally {
    drawn.done();
  }
});

test("while the Contents sheet is open it stands in the register and the page keys are held", async () => {
  const user = userEvent.setup();
  let pressed = 0;
  const drawn = drawSheet(() => {
    pressed += 1;
  });
  try {
    expect(dialogOpen()).toBe(false);
    await user.keyboard("g");
    expect(pressed, "the key of the page does not run while no sheet is open").toBe(1);

    await user.click(outlineButton());
    await screen.findByTestId("issue-outline-sheet");
    await waitFor(() => expect(dialogOpen()).toBe(true));

    await user.keyboard("g");
    expect(pressed, "the key of the page ran while the sheet was open").toBe(1);

    await user.keyboard("{Escape}");
    await waitFor(() => expect(sheet()).toBeNull());
    await waitFor(() => expect(dialogOpen()).toBe(false));

    act(() => outlineButton().focus());
    await user.keyboard("g");
    expect(pressed, "the key of the page stayed held after the sheet closed").toBe(2);
  } finally {
    drawn.done();
  }
});

test("a press on the page beside the Contents sheet leaves it open", async () => {
  const user = userEvent.setup();
  const drawn = drawSheet();
  try {
    await user.click(outlineButton());
    const open = await screen.findByTestId("issue-outline-sheet");

    await user.click(document.body);
    await waitFor(() => expect(dialogOpen()).toBe(true));
    expect(sheet(), "a press on the page closed the sheet").toBe(open);

    await user.keyboard("{Escape}");
    await waitFor(() => expect(sheet()).toBeNull());
  } finally {
    drawn.done();
  }
});
