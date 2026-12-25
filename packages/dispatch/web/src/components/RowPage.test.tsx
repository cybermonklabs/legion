import { expect, test } from "bun:test";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";

import { RowPage } from "./RowPage";

const replies = Array.from({ length: 45 }, (_, index) => `Reply ${index + 1}`);

function Replies(): ReactNode {
  const [offset, setOffset] = useState(0);
  return (
    <RowPage
      label="Replies"
      noun="replies"
      offset={offset}
      onPage={setOffset}
      rowKey={(reply) => reply}
      rows={replies.slice(offset, offset + 20)}
      total={replies.length}
    >
      {(reply) => <li>{reply}</li>}
    </RowPage>
  );
}

test("RowPage mounts one page of 20 rows and Next and Previous replace it", async () => {
  const user = userEvent.setup();
  const view = render(<Replies />);
  try {
    const list = screen.getByRole("list", { name: "Replies" });
    expect(within(list).getAllByRole("listitem")).toHaveLength(20);
    expect(screen.getByText("Replies 1–20 of 45")).toBeDefined();

    await user.click(screen.getByRole("button", { name: "Next ›" }));
    await user.click(screen.getByRole("button", { name: "Next ›" }));
    expect(
      within(list)
        .getAllByRole("listitem")
        .map((row) => row.textContent)
    ).toEqual(replies.slice(40));
    expect(screen.getByText("Replies 41–45 of 45")).toBeDefined();

    await user.click(screen.getByRole("button", { name: "‹ Previous" }));
    expect(within(list).getAllByRole("listitem")).toHaveLength(20);
    expect(within(list).getAllByRole("listitem")[0]?.textContent).toBe("Reply 21");
  } finally {
    view.unmount();
  }
});

test("RowPage draws no pager for a list that fits one page", () => {
  const view = render(
    <RowPage
      label="Replies"
      noun="replies"
      offset={0}
      onPage={() => undefined}
      rowKey={(reply) => reply}
      rows={replies.slice(0, 3)}
      total={3}
    >
      {(reply) => <li>{reply}</li>}
    </RowPage>
  );
  try {
    expect(screen.getAllByRole("listitem")).toHaveLength(3);
    expect(screen.queryByRole("button", { name: "Next ›" })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("RowPage mounts at most 20 rows when a caller asks for a larger page", () => {
  const view = render(
    <RowPage
      label="Replies"
      noun="replies"
      offset={0}
      onPage={() => undefined}
      pageSize={30}
      rowKey={(reply) => reply}
      rows={replies.slice(0, 30)}
      total={replies.length}
    >
      {(reply) => <li>{reply}</li>}
    </RowPage>
  );
  try {
    expect(screen.getAllByRole("listitem")).toHaveLength(20);
    expect(screen.getByText("Replies 1–20 of 45")).toBeDefined();
  } finally {
    view.unmount();
  }
});
