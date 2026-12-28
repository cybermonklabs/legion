import { afterEach, beforeAll, expect, test } from "bun:test";
import { act, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { precedes } from "../../__tests__/document-order";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { referencedByPageAt } from "../../__tests__/graph-fixture";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { showMoreName } from "../issue-page/show-more-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  COUNT_KEY,
  closeList,
  comments,
  control,
  controlOf,
  DETAILS,
  FORMS,
  ISSUE,
  LIST,
  newClient,
  notesBlock,
  openList,
  pagesKey,
  panel,
  rows,
  rowWords,
  stubReads,
} from "./referenced-by-list-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(closeList);

const linkOfRow = (index: number) =>
  rows()[index]?.closest("[data-reference-card]")?.querySelector("a[href]");

for (const form of FORMS) {
  test(`${form.name}: a press whose next rows are held draws them, reads no page, and moves the focus to the first of them`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    const client = newClient();
    client.setQueryData(pagesKey(form), {
      pageParams: [0, 20],
      pages: [referencedByPageAt(ISSUE, LIST, 0), referencedByPageAt(ISSUE, LIST, 20)],
    });
    if (form.page) client.setQueryData(COUNT_KEY, { count: LIST.length });
    openList(form, reads, client);

    await waitFor(() => expect(rows()).toHaveLength(20));
    if (form.page) await waitFor(() => expect(controlOf(form).textContent).toBe(showMoreName(25)));
    await user.click(controlOf(form));
    expect(rows()).toHaveLength(40);
    expect(rowWords()[20]).toBe("Comment 21");
    expect(document.activeElement).toBe(linkOfRow(20) ?? null);
    expect(reads.page).not.toHaveBeenCalled();
  });
}

for (const dialog of [false, true]) {
  for (const form of FORMS) {
    const surface = `${form.name}${dialog ? " in a dialog" : ""}`;
    test(`${surface}: a press whose next rows are not held holds the control at once, reads the next page, draws its rows and moves the focus to the first of them`, async () => {
      const user = userEvent.setup();
      const reads = stubReads();
      openList(form, reads, newClient(), { dialog });
      await waitFor(() => expect(rows()).toHaveLength(20));
      const second = reads.hold(20);

      await user.click(controlOf(form));
      expect(controlOf(form)).toHaveAttribute("aria-disabled", "true");
      await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
      expect(rows()).toHaveLength(20);

      await act(async () => second.resolve(referencedByPageAt(ISSUE, LIST, 20)));
      await waitFor(() => expect(rows()).toHaveLength(40));
      expect(rowWords()[20]).toBe("Comment 21");
      expect(document.activeElement).toBe(linkOfRow(20) ?? null);
      expect(controlOf(form)).not.toHaveAttribute("aria-disabled");
    });
  }
}

for (const dialog of [false, true]) {
  for (const form of FORMS) {
    for (const returns of [false, true]) {
      const surface = `${form.name}${dialog ? " in a dialog" : ""}`;
      test(`${surface}: a next page arriving after Shift+Tab${returns ? " and returning" : ""} draws its rows without moving focus`, async () => {
        const user = userEvent.setup();
        const reads = stubReads();
        openList(form, reads, newClient(), { dialog });
        await waitFor(() => expect(rows()).toHaveLength(20));
        const second = reads.hold(20);
        const more = controlOf(form);
        act(() => more.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
        const elsewhere = linkOfRow(19);
        if (!(elsewhere instanceof HTMLElement)) throw new Error("the last row has no link");
        await user.tab({ shift: true });
        expect(elsewhere).toHaveFocus();
        if (returns) await user.tab();
        const focused = returns ? more : elsewhere;
        expect(focused).toHaveFocus();

        await act(async () => second.resolve(referencedByPageAt(ISSUE, LIST, 20)));
        await waitFor(() => expect(rows()).toHaveLength(40));
        expect(document.activeElement).toBe(focused);
        expect(more).not.toHaveAttribute("aria-disabled");
      });

      test(`${surface}: a next page failing after Shift+Tab${returns ? " and returning" : ""} draws Retry without taking focus`, async () => {
        const user = userEvent.setup();
        const reads = stubReads();
        openList(form, reads, newClient(), { dialog });
        await waitFor(() => expect(rows()).toHaveLength(20));
        const second = reads.hold(20);
        const more = controlOf(form);
        act(() => more.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
        const elsewhere = linkOfRow(19);
        if (!(elsewhere instanceof HTMLElement)) throw new Error("the last row has no link");
        await user.tab({ shift: true });
        expect(elsewhere).toHaveFocus();
        if (returns) {
          await user.tab();
          expect(more).toHaveFocus();
        }

        await act(async () => second.reject(new Error("the next page is down")));
        const retry = await within(panel()).findByRole("button", { name: "Retry" });
        expect(rows()).toHaveLength(20);
        expect(control(form)).toBeNull();
        if (returns) {
          expect(more.isConnected).toBe(false);
          expect(retry).not.toHaveFocus();
        } else {
          expect(elsewhere).toHaveFocus();
        }
      });
    }
  }
}

for (const form of FORMS) {
  test(`${form.name}: a press while the next page's read is out joins it and reads nothing more`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    const second = reads.hold(20);

    await user.click(controlOf(form));
    await user.click(controlOf(form));
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    await act(async () => second.resolve(referencedByPageAt(ISSUE, LIST, 20)));
    await waitFor(() => expect(rows()).toHaveLength(40));
    expect(reads.offsets()).toEqual([0, 20]);
  });
}

for (const settles of ["success", "failure"] as const) {
  test(`the new page's Details: a second press on the label of Show more while the next page's read is out keeps the press for its ${settles}`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    openList(DETAILS, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    const second = reads.hold(20);
    const more = controlOf(DETAILS);
    const label = more.firstElementChild;
    if (!(label instanceof HTMLElement)) throw new Error("Show more has no label element");

    act(() => more.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    await user.click(label);
    expect(more).toHaveFocus();

    await act(async () => {
      if (settles === "success") second.resolve(referencedByPageAt(ISSUE, LIST, 20));
      else second.reject(new Error("the next page is down"));
    });
    if (settles === "success") {
      await waitFor(() => expect(rows()).toHaveLength(40));
      expect(document.activeElement).toBe(linkOfRow(20) ?? null);
    } else {
      const retry = await within(panel()).findByRole("button", { name: "Retry" });
      await waitFor(() => expect(retry).toHaveFocus());
    }
    expect(reads.offsets()).toEqual([0, 20]);
  });
}

for (const dialog of [false, true]) {
  for (const form of FORMS) {
    const surface = `${form.name}${dialog ? " in a dialog" : ""}`;
    test(`${surface}: a next page whose read failed says so under the rows held, with Retry in Show more's place and the focus on it`, async () => {
      const user = userEvent.setup();
      const reads = stubReads();
      openList(form, reads, newClient(), { dialog });
      await waitFor(() => expect(rows()).toHaveLength(20));
      const second = reads.hold(20);
      const restoreFocus = emulateChromiumFocusFixup();

      try {
        act(() => controlOf(form).focus());
        await user.keyboard("{Enter}");
        await act(async () => second.reject(new Error("the next page is down")));
        const retry = await within(panel()).findByRole("button", { name: "Retry" });
        expect(rows()).toHaveLength(20);
        expect(control(form)).toBeNull();
        expect(within(panel()).getAllByText("Referenced by unavailable.")).toHaveLength(1);
        const list = panel().querySelector(":scope > ul");
        expect(
          list !== null && precedes(list, retry),
          "the next page's failure is not drawn under the rows held"
        ).toBe(true);
        await waitFor(() => expect(retry).toHaveFocus());
      } finally {
        restoreFocus();
      }
    });
  }
}

for (const form of FORMS) {
  test(`${form.name}: a press that moves no focus hands it to Retry when its next page fails`, async () => {
    const reads = stubReads();
    openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    const second = reads.hold(20);

    act(() => controlOf(form).click());
    await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
    expect(document.activeElement).toBe(document.body);
    await act(async () => second.reject(new Error("the next page is down")));
    const retry = await within(panel()).findByRole("button", { name: "Retry" });
    await waitFor(() => expect(retry).toHaveFocus());
  });
}

for (const dialog of [false, true]) {
  for (const form of FORMS) {
    const surface = `${form.name}${dialog ? " in a dialog" : ""}`;
    test(`${surface}: the next page's Retry is held while it reads that page again, then draws its rows and moves the focus to the first of them`, async () => {
      const user = userEvent.setup();
      const reads = stubReads();
      openList(form, reads, newClient(), { dialog });
      await waitFor(() => expect(rows()).toHaveLength(20));
      reads.page.mockRejectedValueOnce(new Error("the next page is down"));
      await user.click(controlOf(form));
      const retry = await within(panel()).findByRole("button", { name: "Retry" });
      const again = reads.hold(20);

      act(() => retry.focus());
      await user.keyboard("{Enter}");
      expect(retry).toHaveAttribute("aria-disabled", "true");
      expect(retry).toHaveFocus();
      await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 20]));
      await act(async () => again.resolve(referencedByPageAt(ISSUE, LIST, 20)));
      await waitFor(() => expect(rows()).toHaveLength(40));
      expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
      expect(document.activeElement).toBe(linkOfRow(20) ?? null);
      expect(controlOf(form).textContent).toBe(form.page ? showMoreName(5) : "Show more");
    });
  }
}

for (const dialog of [false, true]) {
  for (const form of FORMS) {
    for (const returns of [false, true]) {
      const surface = `${form.name}${dialog ? " in a dialog" : ""}`;
      test(`${surface}: Retry succeeding after Shift+Tab${returns ? " and returning" : ""} draws its rows without taking focus`, async () => {
        const user = userEvent.setup();
        const reads = stubReads();
        openList(form, reads, newClient(), { dialog });
        await waitFor(() => expect(rows()).toHaveLength(20));
        reads.page.mockRejectedValueOnce(new Error("the next page is down"));
        await user.click(controlOf(form));
        const retry = await within(panel()).findByRole("button", { name: "Retry" });
        const again = reads.hold(20);
        act(() => retry.focus());
        await user.keyboard("{Enter}");
        await waitFor(() => expect(reads.offsets()).toEqual([0, 20, 20]));
        const elsewhere = linkOfRow(19);
        if (!(elsewhere instanceof HTMLElement)) throw new Error("the last row has no link");
        await user.tab({ shift: true });
        expect(elsewhere).toHaveFocus();
        if (returns) {
          await user.tab();
          expect(retry).toHaveFocus();
        }

        await act(async () => again.resolve(referencedByPageAt(ISSUE, LIST, 20)));
        await waitFor(() => expect(rows()).toHaveLength(40));
        expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
        if (returns) {
          expect(retry.isConnected).toBe(false);
          expect(document.activeElement).not.toBe(linkOfRow(20) ?? null);
        } else {
          expect(elsewhere).toHaveFocus();
        }
        expect(controlOf(form).textContent).toBe(form.page ? showMoreName(5) : "Show more");
      });
    }
  }
}

for (const form of FORMS) {
  for (const ending of ["page failure", "Retry success", "final page success"] as const) {
    test(`${form.name} in a dialog: Shift+Tab and immediate return before a microtask ${ending} never hands focus from its removed control`, async () => {
      const user = userEvent.setup({ delay: null });
      const retrying = ending === "Retry success";
      const final = ending === "final page success";
      const list = final ? comments(1, 25) : LIST;
      const reads = stubReads(list);
      openList(form, reads, newClient(), { dialog: true });
      await waitFor(() => expect(rows()).toHaveLength(20));
      if (retrying) {
        reads.page.mockRejectedValueOnce(new Error("the next page is down"));
        await user.click(controlOf(form));
      }
      const origin = retrying
        ? await within(panel()).findByRole("button", { name: "Retry" })
        : controlOf(form);
      const next = reads.hold(20);
      act(() => origin.focus());
      await user.keyboard("{Enter}");
      expect(reads.offsets()).toEqual(retrying ? [0, 20, 20] : [0, 20]);
      const elsewhere = linkOfRow(19);
      if (!(elsewhere instanceof HTMLElement)) throw new Error("the last row has no link");
      let left = false;
      elsewhere.addEventListener(
        "focus",
        () => {
          left = document.activeElement === elsewhere;
          origin.focus();
          queueMicrotask(() => {
            if (ending === "page failure") next.reject(new Error("the next page is down"));
            else next.resolve(referencedByPageAt(ISSUE, list, 20));
          });
        },
        { once: true }
      );

      await user.tab({ shift: true });
      await act(async () => {});
      await afterFrameAndTasks();
      expect(left).toBe(true);
      expect(rows()).toHaveLength(ending === "page failure" ? 20 : final ? 25 : 40);
      expect(origin.isConnected).toBe(false);
      expect(document.activeElement).toBe(document.body);
      if (final) {
        expect(control(form)).toBeNull();
        expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
      } else if (retrying) {
        expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
        expect(controlOf(form).textContent).toBe(form.page ? showMoreName(5) : "Show more");
      } else {
        expect(within(panel()).getByRole("button", { name: "Retry" })).toBeInTheDocument();
        expect(control(form)).toBeNull();
      }
    });
  }
}

for (const form of FORMS) {
  test(`${form.name}: a shifted page counts only unique drawn rows as shown and the next press focuses its first new row`, async () => {
    const user = userEvent.setup();
    const before = [notesBlock("b1"), ...comments(1, 44)];
    const reads = stubReads(before);
    reads.count.mockResolvedValue({ count: 45 });
    openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));
    if (form.page) await waitFor(() => expect(controlOf(form).textContent).toBe(showMoreName(25)));

    reads.rows = [notesBlock("b0"), ...before];
    await user.click(controlOf(form));
    await waitFor(() => expect(rows()).toHaveLength(39));
    if (form.page) expect(controlOf(form).textContent).toBe(showMoreName(6));
    await user.click(controlOf(form));
    await waitFor(() => expect(rows()).toHaveLength(45));
    expect(document.activeElement).toBe(linkOfRow(39) ?? null);
    expect(reads.offsets()).toEqual([0, 20, 40]);
    expect(control(form)).toBeNull();
  });
}
