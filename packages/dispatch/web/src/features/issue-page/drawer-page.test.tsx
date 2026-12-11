import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { Profiler, type ReactNode } from "react";

import type { IssueDetails } from "../../api/types";
import { useOpenDetailsAt } from "./details-rows";
import { useDrawerPage } from "./drawer-page";
import { MarginSlotProvider, useDetailsHold, useMarginDrawer } from "./margin-slot";

/** The issue the page is open on, as far as the root's hand-off to Details reads it. */
const issue = {
  artifacts: [],
  key: "CORE-1",
  primary_artifact_id: null,
} as unknown as IssueDetails;

/** The new page's root as far as Details goes (`IssueOutlinePage.tsx`): it hands the shell's
 *  drawer the page's words and its address rule (`useDrawerPage`). */
function PageRoot(): null {
  useDrawerPage(issue);
  return null;
}

/** A slot of the page that draws nothing of whether Details is open: a control that opens Details
 *  at a row, as the header's slots draw theirs (`useOpenDetailsAt`). */
function RowOpenerSlot(): ReactNode {
  const openDetailsAt = useOpenDetailsAt();
  return (
    <button onClick={() => openDetailsAt("labels")} type="button">
      Labels
    </button>
  );
}

/** The Details control as the header's first row draws it (`IssueIdentityRow.tsx`): it reads
 *  whether Details is open and whether the root has handed Details the page, and its press opens
 *  and shuts Details as the reader's own. */
function DetailsControl(): ReactNode {
  const details = useMarginDrawer();
  return (
    <button
      aria-expanded={details?.open}
      data-page={details?.page === undefined ? "none" : "set"}
      onClick={() => details?.setOpen(!details.open, true)}
      type="button"
    >
      Details
    </button>
  );
}

/** Details as the shell holds it on the new page's frame (`app.tsx`'s `useDetailsHold`). */
function Shell({ children }: { children: ReactNode }): ReactNode {
  const hold = useDetailsHold();
  return (
    <MarginSlotProvider drawsSlot held={{ hold, issue: issue.key }}>
      {children}
    </MarginSlotProvider>
  );
}

// The page's root draws every slot of the page (`IssueOutlinePage.tsx`), and reads the shell's
// drawer only to hand it the page (`useDrawerPage`). So an open or a close of Details draws the
// root no further time: drawn again by each, it drew every slot again inside the press, before
// the frame that shows Details open.
test("the page's root is drawn no further time as the Details control opens and shuts Details", () => {
  const commits: string[] = [];
  const view = render(
    <Shell>
      <Profiler id="page-root" onRender={(_id, phase) => commits.push(phase)}>
        <PageRoot />
      </Profiler>
      <DetailsControl />
    </Shell>
  );
  try {
    const control = screen.getByRole("button", { name: "Details" });
    expect(control.getAttribute("data-page"), "the root handed Details no page").toBe("set");
    const drawn = commits.length;
    act(() => control.click());
    expect(control.getAttribute("aria-expanded"), "the press opened no Details").toBe("true");
    act(() => control.click());
    expect(control.getAttribute("aria-expanded"), "the press left Details open").toBe("false");
    expect(commits.slice(drawn), "an open or a close of Details drew the page's root").toEqual([]);
  } finally {
    view.unmount();
  }
});

/** What a case counts of `ShellFrame`: each render of the frame itself, and each commit of the
 *  page's root and of its slot. */
interface FrameDraws {
  frame: number;
  readonly root: string[];
  readonly slot: string[];
}

/** The shell's frame as `app.tsx`'s `AppShell` draws it: it holds Details (`useDetailsHold`), and
 *  makes in its own render what it draws under it, as the shell makes the routes': the new page's
 *  root, a slot of the page that draws nothing of Details, and the Details control. A render of
 *  the frame draws each of them again. */
function ShellFrame({ draws }: { draws: FrameDraws }): ReactNode {
  draws.frame += 1;
  const hold = useDetailsHold();
  return (
    <MarginSlotProvider drawsSlot held={{ hold, issue: issue.key }}>
      <Profiler id="page-root" onRender={(_id, phase) => draws.root.push(phase)}>
        <PageRoot />
      </Profiler>
      <Profiler id="slot" onRender={(_id, phase) => draws.slot.push(phase)}>
        <RowOpenerSlot />
      </Profiler>
      <DetailsControl />
    </MarginSlotProvider>
  );
}

// The shell holds whether Details is open outside its own state (`DetailsHold`), so an open or a
// close of Details draws the drawer's readers again and not the shell: a render of the shell
// draws the routes under it again, the new page's root and every slot of the page among them,
// inside the press, before the frame that shows Details open.
test("an open or a close of Details draws neither the shell's frame, nor the page's root, nor a slot that draws none of Details", () => {
  const draws: FrameDraws = { frame: 0, root: [], slot: [] };
  const view = render(<ShellFrame draws={draws} />);
  try {
    const control = screen.getByRole("button", { name: "Details" });
    expect(control.getAttribute("data-page"), "the root handed Details no page").toBe("set");
    const frames = draws.frame;
    const rooted = draws.root.length;
    const slotted = draws.slot.length;
    act(() => control.click());
    expect(control.getAttribute("aria-expanded"), "the press opened no Details").toBe("true");
    act(() => control.click());
    expect(control.getAttribute("aria-expanded"), "the press left Details open").toBe("false");
    expect(draws.frame - frames, "an open or a close of Details drew the shell's frame").toBe(0);
    expect(draws.root.slice(rooted), "an open or a close of Details drew the page's root").toEqual(
      []
    );
    expect(
      draws.slot.slice(slotted),
      "an open or a close of Details drew a slot that draws none of it"
    ).toEqual([]);
  } finally {
    view.unmount();
  }
});
