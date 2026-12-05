import { afterEach, beforeEach, expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";

import { nextFrame } from "../../__tests__/frames";
import { PHONE_WIDTH } from "../margin/margin-fixture";
import { parseIssuePath } from "../refs/page-routes";
import { OutlineSheet } from "./contents-frame";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import { presetPath } from "./issue-address";
import { CONTROL_LABELS } from "./page-words";
import { ProvidersSlot } from "./slots/providers";
import { SLOT_FILLED, StageSlot, type ViewSlots } from "./slots/stage";
import { AppProviders, stubReads } from "./slots/stage-fixtures";
import { useWriteWords } from "./view-row-tools";

/**
 * The Outline sheet below 1024 px (`contents-frame.tsx`'s `OutlineSheet`, root R14, part N's
 * R4): every control in it that moves the page to another view or another node closes it, and a
 * control that only writes the words filter's `?q=` leaves it open. The controls the view row
 * hands the sheet are stand-ins here, each a press that moves the address the way one of them
 * does; the brief rows are the sheet's own (`IssueThreeThings.tsx`'s `BriefRow`).
 */

const ISSUE = issueDetails();
const CONVERSATION = presetPath(ISSUE.key, "conversation");

/** A view the stage draws in place of the outline: a tree with one tab-stop row, which the stage
 *  gives the focus to where nothing holds it, as `slots/stage.test.tsx`'s stand-in. */
function RowsView(): ReactNode {
  return (
    <div aria-label={CONTROL_LABELS.tree} role="tree">
      <div aria-level={1} data-node-row="" role="treeitem" tabIndex={0}>
        The first step.
      </div>
    </div>
  );
}

/** The views the stage draws where a case draws the stage: the plan and the checks are
 *  `RowsView`, and Conversation is the outline itself. */
const VIEWS: ViewSlots = {
  conversation: undefined,
  dashboard: undefined,
  decisions: undefined,
  documents: undefined,
  plan: RowsView,
  spec: undefined,
  threads: undefined,
  verification: RowsView,
};

/** A control the sheet holds that moves the page to `to`, as a view control does. */
function MoveTo({ label, to }: { label: string; to: string }): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(to)} type="button">
      {label}
    </button>
  );
}

/** A control the sheet holds that writes `words` into `?q=` through the words filter's own
 *  writer (`useWriteWords`), as the box in the sheet does. */
function WriteWords({ words }: { words: string }): ReactNode {
  const write = useWriteWords(ISSUE.key);
  return (
    <button onClick={() => write(words)} type="button">
      Filter by {words}
    </button>
  );
}

/** The Outline control and its sheet at the address the router holds, with `tools` in the sheet,
 *  under the page's own providers, as the view row draws it; and the stage under it where
 *  `stage` says so, with `VIEWS`. Where the router is, with Back. */
function Page({ stage, tools }: { stage: boolean; tools: ReactNode }): ReactNode {
  const { hash, pathname, search } = useLocation();
  const navigate = useNavigate();
  const route = parseIssuePath(pathname, search);
  if (route === undefined) throw new Error(`${pathname} names no route`);
  return (
    <ProvidersSlot issue={ISSUE} route={route}>
      <OutlineSheet slot={{ issue: ISSUE, route }} tools={tools} />
      {stage ? <StageSlot filled={SLOT_FILLED} issue={ISSUE} route={route} views={VIEWS} /> : null}
      <output data-testid="where">{`${pathname}${search}${hash}`}</output>
      <button onClick={() => navigate(-1)} type="button">
        Back
      </button>
    </ProvidersSlot>
  );
}

/** The page at `address`, with `tools` in the Outline sheet, and the stage where `stage` says so. */
function drawPage(
  address: string,
  { stage = false, tools = null }: { stage?: boolean; tools?: ReactNode } = {}
): RenderResult {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <MemoryRouter initialEntries={[address]}>
      <AppProviders client={client}>
        <Page stage={stage} tools={tools} />
      </AppProviders>
    </MemoryRouter>
  );
}

/** Sets the window's own width until the restore it returns runs. */
function windowWidth(width: number): () => void {
  const window_ = window as unknown as {
    happyDOM: { setViewport(size: { width: number }): void };
    innerWidth: number;
  };
  const was = window_.innerWidth;
  window_.happyDOM.setViewport({ width });
  return () => window_.happyDOM.setViewport({ width: was });
}

/** The Outline control. */
function outlineControl(): HTMLElement {
  return screen.getByRole("button", { name: CONTROL_LABELS.outline });
}

/** The Outline sheet, where it is drawn. */
function sheet(): HTMLElement | null {
  return screen.queryByTestId("issue-outline-sheet");
}

/** Where the router is. */
function where(): string {
  return screen.getByTestId("where").textContent ?? "";
}

/** Opens the Outline sheet from its control, as a press does, and hands it back. */
async function openSheet(user: UserEvent): Promise<HTMLElement> {
  await user.click(outlineControl());
  return await screen.findByTestId("issue-outline-sheet");
}

let restoreWidth: () => void = () => {};
let restoreReads: { mockRestore(): void }[] = [];

beforeEach(() => {
  restoreWidth = windowWidth(PHONE_WIDTH);
  restoreReads = stubReads();
});

afterEach(() => {
  for (const read of restoreReads) read.mockRestore();
  restoreWidth();
});

test("a control in the Outline sheet that opens another view closes the sheet, and Back does not open it again", async () => {
  const user = userEvent.setup();
  const plan = presetPath(ISSUE.key, "plan");
  const view = drawPage(CONVERSATION, { tools: <MoveTo label="Open the plan" to={plan} /> });
  try {
    const opened = await openSheet(user);
    await user.click(within(opened).getByRole("button", { name: "Open the plan" }));
    expect(where()).toBe(plan);
    expect(sheet(), "the Outline sheet stays open over the view the control opened").toBeNull();
    expect(outlineControl()).toHaveAttribute("aria-expanded", "false");
    await user.click(screen.getByRole("button", { name: "Back" }));
    expect(where()).toBe(CONVERSATION);
    expect(sheet(), "Back to where the sheet was opened opens it again").toBeNull();
  } finally {
    view.unmount();
  }
});

test("a control in the Outline sheet that goes to a node of the same view closes the sheet", async () => {
  const user = userEvent.setup();
  const node = `${CONVERSATION}#b-r1`;
  const view = drawPage(CONVERSATION, { tools: <MoveTo label="Go to the first rule" to={node} /> });
  try {
    const opened = await openSheet(user);
    await user.click(within(opened).getByRole("button", { name: "Go to the first rule" }));
    expect(where()).toBe(node);
    expect(sheet(), "the Outline sheet stays open over the node the control went to").toBeNull();
    expect(outlineControl()).toHaveAttribute("aria-expanded", "false");
  } finally {
    view.unmount();
  }
});

test("words typed into the filter in the Outline sheet leave the sheet open", async () => {
  const user = userEvent.setup();
  const view = drawPage(CONVERSATION, { tools: <WriteWords words="words" /> });
  try {
    const opened = await openSheet(user);
    await user.click(within(opened).getByRole("button", { name: "Filter by words" }));
    expect(where()).toBe(`${CONVERSATION}?q=words`);
    expect(sheet(), "the words filter closed the Outline sheet").toBe(opened);
    expect(outlineControl()).toHaveAttribute("aria-expanded", "true");
  } finally {
    view.unmount();
  }
});

// The Outline control is the view row's control that opened the sheet, and a press on a view
// row's control leaves the focus on that control, as the brief row's own press leaves it where it
// is (`IssueThreeThings.tsx`'s `BriefRow`). So the sheet's dialog gives the focus back to the
// Outline control as the move shuts the sheet, and the view the row opened leaves it there, as a
// view leaves a focus a control holds (`slots/stage.tsx`'s `ViewStage`, `slots/stage.test.tsx`).
test("a brief row of the Outline sheet opens its view and closes the sheet, with the focus back on the Outline control", async () => {
  const user = userEvent.setup();
  for (const [label, preset] of [
    [CONTROL_LABELS.in_short_how, "plan"],
    [CONTROL_LABELS.in_short_shown, "verification"],
  ] as const) {
    const view = drawPage(CONVERSATION, { stage: true });
    try {
      const opened = await openSheet(user);
      await user.click(await within(opened).findByRole("button", { name: label }));
      expect(where(), label).toBe(presetPath(ISSUE.key, preset));
      expect(sheet(), `the Outline sheet stays open over the view "${label}" opened`).toBeNull();
      // The view is drawn, and its stage has had the frame it takes a loose focus in.
      await within(view.container).findByRole("treeitem");
      await nextFrame();
      expect(document.activeElement, `"${label}" left the focus off the Outline control`).toBe(
        outlineControl()
      );
    } finally {
      view.unmount();
    }
  }
});

test("a press on the Outline control with the sheet open closes the sheet and leaves the focus on the control", async () => {
  const user = userEvent.setup();
  const view = drawPage(CONVERSATION);
  try {
    await openSheet(user);
    await user.click(outlineControl());
    expect(sheet(), "a press on the Outline control left the Outline sheet open").toBeNull();
    expect(outlineControl()).toHaveAttribute("aria-expanded", "false");
    // The dialog gives the focus back in a passive effect of the commit that shut the sheet.
    await nextFrame();
    expect(document.activeElement, "the press left the focus off the Outline control").toBe(
      outlineControl()
    );
  } finally {
    view.unmount();
  }
});

// WebKit's press focuses no button, so the focus the dialog gives back as the sheet shuts is the
// one that held it as the sheet opened, here the page's body: the toggle itself must leave the
// focus on the control. The element's own `click()`, which moves no focus, is that press.
test("a press that focuses no button on the Outline control with the sheet open leaves the focus on the control", async () => {
  const view = drawPage(CONVERSATION);
  try {
    act(() => outlineControl().click());
    await screen.findByTestId("issue-outline-sheet");
    await nextFrame();
    act(() => outlineControl().click());
    expect(sheet(), "a press on the Outline control left the Outline sheet open").toBeNull();
    await nextFrame();
    expect(document.activeElement, "the press left the focus off the Outline control").toBe(
      outlineControl()
    );
  } finally {
    view.unmount();
  }
});
