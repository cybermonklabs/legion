import { afterEach, expect, test } from "bun:test";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef } from "react";
import { BrowserRouter, Route, Routes, useNavigate } from "react-router-dom";
import { keptRowOf, useBackToTheRow } from "./back-to-the-row";

afterEach(() => {
  cleanup();
  window.history.replaceState(null, "", "/");
});

function Rows({ ids }: { readonly ids: readonly string[] }) {
  const list = useRef<HTMLUListElement>(null);
  const navigate = useNavigate();
  useBackToTheRow(() => list.current, true);
  return (
    <>
      <button onClick={() => navigate("/elsewhere")} type="button">
        Leave
      </button>
      <textarea aria-label="Reply" />
      <ul ref={list}>
        {ids.map((id) => (
          <li data-inbox-row={id} key={id} tabIndex={-1}>
            {id}
          </li>
        ))}
      </ul>
    </>
  );
}

function drawList(ids: readonly string[]) {
  return render(
    <BrowserRouter>
      <Routes>
        <Route element={<Rows ids={ids} />} path="/" />
        <Route element={<p>Elsewhere</p>} path="/elsewhere" />
      </Routes>
    </BrowserRouter>
  );
}

async function leaveFrom(id: string) {
  act(() => screen.getByText(id).focus());
  act(() => screen.getByRole("button", { name: "Leave" }).click());
  await screen.findByText("Elsewhere");
}

async function back() {
  await act(async () => {
    const popped = Promise.withResolvers<void>();
    window.addEventListener("popstate", () => popped.resolve(), { once: true });
    window.history.back();
    await popped.promise;
  });
}

test("leaving a list keeps the row the reader left and the rows beside it in the entry they left", async () => {
  drawList(["a", "b", "c", "d"]);
  await leaveFrom("b");
  await back();
  expect(keptRowOf((window.history.state as { usr?: unknown } | null)?.usr)).toEqual({
    id: "b",
    near: ["c", "d", "a"],
    top: 0,
  });
});

test("Back to the list gives the focus to the row the reader left", async () => {
  drawList(["a", "b", "c", "d"]);
  await leaveFrom("c");
  await back();
  await waitFor(() => expect(document.activeElement).toBe(screen.getByText("c")));
});

test("Back to a list that lost the row gives the focus to the row after it", async () => {
  const drawn = drawList(["a", "b", "c", "d"]);
  await leaveFrom("b");
  drawn.unmount();
  drawList(["a", "c", "d"]);
  await screen.findByText("Elsewhere");
  await back();
  await waitFor(() => expect(document.activeElement).toBe(screen.getByText("c")));
});

test("words typed in a text field beside the list write nothing into the entry", async () => {
  drawList(["a", "b"]);
  act(() => screen.getByText("a").focus());
  const reply = screen.getByRole("textbox", { name: "Reply" });
  act(() => reply.focus());
  await userEvent.keyboard("Half a reply");
  expect(keptRowOf((window.history.state as { usr?: unknown } | null)?.usr)).toBeUndefined();
});
