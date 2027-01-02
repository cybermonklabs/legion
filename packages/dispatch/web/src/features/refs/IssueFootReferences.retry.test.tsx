import { afterEach, beforeAll, expect, test } from "bun:test";
import { act, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { emulateChromiumFocusFixup } from "../../__tests__/chromium-focus-fixup";
import { referencedByPageAt } from "../../__tests__/graph-fixture";
import { settleFocus } from "../issue-page/issue-fixtures";
import { footControl, footList, PAGES, renderFoot } from "./foot-references-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  comments,
  DETAILS,
  type Form,
  HEADER,
  ISSUE,
  pagesKey,
  stubReads,
} from "./referenced-by-list-fixture";
import type { ReferencedByPage } from "./referenced-by-pages";

const ONE_ROW = comments(1, 1);
const FAILURE = new Error("the read is down");

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let cleanup: (() => void) | undefined;
afterEach(() => {
  cleanup?.();
  cleanup = undefined;
});

function openedList(): HTMLElement {
  const list = footList();
  if (list === null) throw new Error("the foot draws no open list");
  return list;
}

function drawFoot(form: Form) {
  const user = userEvent.setup();
  const reads = stubReads(ONE_ROW);
  const { client, unmount } = renderFoot(form);
  const stopBlurring = emulateChromiumFocusFixup();
  cleanup = () => {
    stopBlurring();
    unmount();
    reads.restore();
  };
  return {
    client,
    open: () => user.click(footControl()),
    readAgain: () => act(() => client.refetchQueries({ exact: true, queryKey: pagesKey(form) })),
    reads,
    user,
  };
}

async function openOnAFailure(form: Form) {
  const foot = drawFoot(form);
  foot.reads.page.mockRejectedValueOnce(FAILURE);
  await foot.open();
  const list = openedList();
  const retry = await within(list).findByRole("button", { name: "Retry" });
  const pressRetry = async () => {
    const answer = Promise.withResolvers<ReferencedByPage>();
    foot.reads.page.mockImplementationOnce(() => answer.promise);
    act(() => retry.focus());
    await foot.user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
    return answer;
  };
  return { ...foot, list, pressRetry, retry };
}

test.each(PAGES)(
  "at the foot of %s, Retry keeps the focus and the line that says the failure while the read it sent is out, and a second press sends none",
  async (_name, form) => {
    const { list, pressRetry, reads, retry, user } = await openOnAFailure(form);
    await pressRetry();
    expect(reads.page).toHaveBeenCalledTimes(2);
    expect(retry, "Retry turned disabled while the read it sent is out").toBeEnabled();
    expect(retry).toHaveFocus();
    expect(within(list).getByText("Referenced by unavailable.")).toBeInTheDocument();
    expect(within(list).queryByText("Loading references…")).toBeNull();
    await user.keyboard("{Enter}");
    expect(reads.page, "a press while the read is out sent another").toHaveBeenCalledTimes(2);
    expect(retry).toHaveFocus();
  }
);

test.each(
  PAGES.flatMap(([name, form]) => [
    [name, "the list's first link", "with a row", form, ONE_ROW] as const,
    [name, "the control", "with nothing", form, []] as const,
  ])
)(
  "at the foot of %s, Retry hands its focus to %s once the read it sent answers %s",
  async (_name, _to, _answer, form, answered) => {
    const { list, pressRetry, retry } = await openOnAFailure(form);
    const control = footControl();
    const answer = await pressRetry();
    await act(async () => answer.resolve(referencedByPageAt(ISSUE, answered, 0)));
    await waitFor(() => expect(retry).not.toBeInTheDocument());
    await settleFocus();
    expect(document.activeElement).toBe(
      answered.length === 0 ? control : (within(list).getAllByRole("link")[0] ?? null)
    );
  }
);

test("the line at the foot, gone as an event's read of the list answers, leaves the focus its Retry held on the page's body", async () => {
  const { readAgain, retry } = await openOnAFailure(DETAILS);
  act(() => retry.focus());
  await readAgain();
  await waitFor(() => expect(retry).not.toBeInTheDocument());
  await settleFocus();
  expect(document.activeElement).toBe(document.body);
});

test("a Retry at the foot whose read failed again hands nothing on once an event's read of the list answers", async () => {
  const { pressRetry, readAgain, retry } = await openOnAFailure(DETAILS);
  const answer = await pressRetry();
  await act(async () => answer.reject(FAILURE));
  await waitFor(() => expect(retry).not.toHaveAttribute("aria-disabled"));
  expect(retry).toHaveFocus();
  await readAgain();
  await waitFor(() => expect(retry).not.toBeInTheDocument());
  await settleFocus();
  expect(document.activeElement).toBe(document.body);
});

test("at the new page's foot, a refresh that fails over the list it holds keeps the list and draws no line", async () => {
  const { client, open, readAgain, reads } = drawFoot(DETAILS);
  await open();
  const list = openedList();
  await within(list).findByText("Comment 1 cites the issue.");
  reads.page.mockRejectedValueOnce(FAILURE);
  await readAgain();
  const read = client.getQueryState(pagesKey(DETAILS));
  expect([read?.status, read?.data !== undefined]).toEqual(["error", true]);
  expect(within(list).queryByText("Referenced by unavailable.")).toBeNull();
  expect(within(list).queryByRole("button", { name: "Retry" })).toBeNull();
  expect(list).toHaveTextContent("Comment 1 cites the issue.");
});

test("at today's foot, a refresh that fails draws its line over the list it holds, and its Retry is held while the read it sent is out", async () => {
  const { open, readAgain, reads, user } = drawFoot(HEADER);
  await open();
  const list = openedList();
  await within(list).findByText("Comment 1 cites the issue.");
  reads.page.mockRejectedValueOnce(FAILURE);
  await readAgain();
  const retry = await within(list).findByRole("button", { name: "Retry" });
  expect(list).toHaveTextContent("Comment 1 cites the issue.");
  reads.hold(0);
  await user.click(retry);
  await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
  expect(retry).toBeEnabled();
});
