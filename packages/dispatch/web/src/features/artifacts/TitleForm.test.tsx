import { afterEach, expect, test } from "bun:test";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { pressArms } from "../../__tests__/armed-press";
import { TitleForm } from "./TitleForm";

afterEach(cleanup);

const REASON = "This issue is closed. Reopen it to add a document.";

function Form({
  onSubmit = () => {},
  pending = false,
  refusal = null,
  refusalShownBy,
}: {
  readonly onSubmit?: (title: string) => void;
  readonly pending?: boolean;
  readonly refusal?: string | null;
  readonly refusalShownBy?: string;
}): ReactNode {
  return (
    <>
      <p id="line">{REASON}</p>
      <TitleForm
        busyLabel="Creating…"
        formLabel="New document"
        idle={null}
        onCancel={() => {}}
        onTitleSubmit={onSubmit}
        open
        pending={pending}
        refusal={refusal}
        refusalShownBy={refusalShownBy}
        submitLabel="Create"
      />
    </>
  );
}

test("the submit button submits the form by a press that arms the hand-off", async () => {
  const user = userEvent.setup();
  const sent: string[] = [];
  render(<Form onSubmit={(title) => sent.push(title)} />);
  await user.click(screen.getByRole("textbox", { name: "Title" }));
  await user.paste("Design notes");
  const create = screen.getByRole("button", { name: "Create" });
  expect(create).toHaveAttribute("type", "submit");
  expect(await pressArms(() => user.click(create))).toBe(true);
  expect(sent).toEqual(["Design notes"]);
  await user.click(screen.getByRole("textbox", { name: "Title" }));
  expect(await pressArms(() => user.keyboard("{Enter}"))).toBe(true);
  expect(sent).toEqual(["Design notes", "Design notes"]);
});

test("the submit button of a write in progress is busy, says so and submits nothing", async () => {
  const user = userEvent.setup();
  const sent: string[] = [];
  render(<Form onSubmit={(title) => sent.push(title)} pending />);
  const create = screen.getByRole("button", { name: "Creating…" });
  expect(create).toHaveAttribute("aria-busy", "true");
  expect(create).toHaveAttribute("aria-disabled", "true");
  await user.click(screen.getByRole("textbox", { name: "Title" }));
  await user.paste("Design notes");
  await user.click(create);
  expect(sent).toEqual([]);
});

test.each([
  ["the page says why is described by that line", "line", 1],
  ["nothing else says why carries its reason", undefined, 2],
] as const)("a refused submit button where %s", async (_, shownBy, drawn) => {
  const user = userEvent.setup();
  const sent: string[] = [];
  render(<Form onSubmit={(title) => sent.push(title)} refusal={REASON} refusalShownBy={shownBy} />);
  const create = screen.getByRole("button", { name: "Create" });
  expect(create).toHaveAttribute("title", REASON);
  const reason = document.getElementById(create.getAttribute("aria-describedby") ?? "");
  expect(reason?.textContent).toBe(REASON);
  expect(reason?.id === "line").toBe(shownBy === "line");
  expect(screen.getAllByText(REASON)).toHaveLength(drawn);
  await user.click(screen.getByRole("textbox", { name: "Title" }));
  await user.paste("Design notes");
  await user.click(create);
  expect(sent).toEqual([]);
});
