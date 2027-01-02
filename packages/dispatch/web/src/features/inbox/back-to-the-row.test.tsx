import { afterEach, expect, test } from "bun:test";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { useEffect, useRef, useState } from "react";
import { BrowserRouter, Route, Routes, useNavigate } from "react-router-dom";
import { keptRowAmong } from "../../components/list-pane/kept-rows";
import { useBackToTheRow } from "./back-to-the-row";

afterEach(() => {
  cleanup();
  window.history.replaceState(null, "", "/");
});

function LateRows({ ids }: { readonly ids: readonly string[] }) {
  const [drawn, setDrawn] = useState(false);
  useEffect(() => {
    const timer = setTimeout(() => setDrawn(true), 30);
    return () => clearTimeout(timer);
  }, []);
  return drawn
    ? ids.map((id) => (
        <li data-inbox-row={id} key={id} tabIndex={-1}>
          {id}
        </li>
      ))
    : null;
}

interface Later {
  readonly ids: readonly string[];
  readonly ms: number;
}

function Rows({
  ids,
  late = false,
  later,
  listAfter,
  selected,
}: {
  readonly ids: readonly string[];
  readonly late?: boolean;
  readonly later?: Later;
  readonly listAfter?: number;
  readonly selected?: string;
}) {
  const [listed, setListed] = useState(listAfter === undefined);
  useEffect(() => {
    if (listAfter === undefined) return;
    const timer = setTimeout(() => setListed(true), listAfter);
    return () => clearTimeout(timer);
  }, [listAfter]);
  const [drawn, setDrawn] = useState(ids);
  useEffect(() => {
    if (later === undefined) return;
    const timer = setTimeout(() => setDrawn(later.ids), later.ms);
    return () => clearTimeout(timer);
  }, [later]);
  const list = useRef<HTMLUListElement>(null);
  const navigate = useNavigate();
  useBackToTheRow(() => list.current, true);
  return (
    <main tabIndex={-1}>
      <button onClick={() => navigate("/elsewhere")} type="button">
        Leave
      </button>
      <button onClick={() => navigate("/?open=d")} type="button">
        Open
      </button>
      {listed ? (
        <ul ref={list}>
          {late ? <LateRows ids={ids} /> : null}
          {(late ? [] : drawn).map((id) => (
            <li
              data-inbox-row={id}
              data-inbox-selected={id === selected ? "true" : undefined}
              key={id}
              tabIndex={-1}
            >
              {id}
            </li>
          ))}
        </ul>
      ) : (
        <p>Loading</p>
      )}
    </main>
  );
}

function Elsewhere() {
  const navigate = useNavigate();
  return (
    <>
      <p>Elsewhere</p>
      <button onClick={() => navigate("/")} type="button">
        List
      </button>
    </>
  );
}

function drawList(
  ids: readonly string[],
  selected?: string,
  late = false,
  later?: Later,
  listAfter?: number
) {
  return render(
    <BrowserRouter>
      <Routes>
        <Route
          element={
            <Rows ids={ids} late={late} later={later} listAfter={listAfter} selected={selected} />
          }
          path="/"
        />
        <Route element={<Elsewhere />} path="/elsewhere" />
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

test("each visit of the list gets back the row the reader left that visit from", async () => {
  drawList(["a", "b", "c", "d"]);
  await leaveFrom("b");
  act(() => screen.getByRole("button", { name: "List" }).click());
  await screen.findByRole("button", { name: "Leave" });
  await leaveFrom("d");
  await back();
  await waitFor(() => expect(document.activeElement).toBe(screen.getByText("d")));
  await back();
  await screen.findByText("Elsewhere");
  await back();
  await waitFor(() => expect(document.activeElement).toBe(screen.getByText("b")));
});

test("Back to the list gives the focus to the selected row the reader left, though it never held the focus", async () => {
  drawList(["a", "b", "c", "d"], "c");
  act(() => screen.getByRole("button", { name: "Leave" }).click());
  await screen.findByText("Elsewhere");
  await back();
  await waitFor(() => expect(document.activeElement).toBe(screen.getByText("c")));
});

test("Back returns to the list's entry with its whole search part", async () => {
  window.history.replaceState(null, "", "/?conversation=tree&assignee=everyone");
  drawList(["a", "b", "c"]);
  await leaveFrom("b");
  await back();
  expect(window.location.search).toBe("?conversation=tree&assignee=everyone");
  await waitFor(() => expect(document.activeElement).toBe(screen.getByText("b")));
});

test("a list drawn again on the same entry with no Back leaves the focus where it is", () => {
  const drawn = drawList(["a", "b"]);
  act(() => screen.getByText("b").focus());
  act(() => {
    screen.getByText("b").dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "x" }));
  });
  drawn.unmount();
  drawList(["a", "b"]);
  expect(document.activeElement).not.toBe(screen.getByText("b"));
});

test("Back to a list that draws its rows a moment later still gives the focus to the row the reader left", async () => {
  drawList(["a", "b", "c"], undefined, true);
  await screen.findByText("b");
  await leaveFrom("b");
  await back();
  await waitFor(() => expect(document.activeElement).toBe(screen.getByText("b")));
});

test("a Back between two entries of a list that stays on the screen leaves the focus to the list", async () => {
  drawList(["a", "b", "c", "d"]);
  act(() => screen.getByText("b").focus());
  act(() => screen.getByRole("button", { name: "Open" }).click());
  act(() => screen.getByText("d").focus());
  await back();
  await Bun.sleep(50);
  expect(document.activeElement).toBe(screen.getByText("d"));
});

test("the nearest kept row that a list still holds takes the place of the row the reader left", async () => {
  drawList(["a", "b", "c", "d"]);
  await leaveFrom("b");
  await back();
  const entry = (window.history.state as { key?: string } | null)?.key ?? "default";
  expect(keptRowAmong(entry, (id) => id !== "b")).toBe("c");
  expect(keptRowAmong(entry, (id) => id === "a")).toBe("a");
});

test("a list that chooses its own row gets no kept row for an entry the reader did not come back to", async () => {
  drawList(["a", "b", "c", "d"]);
  await leaveFrom("b");
  act(() => screen.getByRole("button", { name: "List" }).click());
  await screen.findByText("c");
  const pushed = (window.history.state as { key?: string } | null)?.key ?? "default";
  await leaveFrom("c");
  expect(keptRowAmong(pushed, () => true)).toBeUndefined();
  await back();
  expect(keptRowAmong(pushed, () => true)).toBe("c");
});

test("a row drawn a moment after Back takes the focus from the neighbour that held it meanwhile", async () => {
  const drawn = drawList(["a", "b", "c", "d"]);
  await leaveFrom("b");
  drawn.unmount();
  drawList(["a", "c", "d"], undefined, false, { ids: ["d", "a", "b", "c"], ms: 100 });
  await screen.findByText("Elsewhere");
  await back();
  expect(document.activeElement).toBe(screen.getByText("c"));
  await screen.findByText("b");
  await waitFor(() => expect(document.activeElement).toBe(screen.getByText("b")));
});

test("a row taken away after the app moved the focus to a control leaves the focus on that control", async () => {
  const drawn = drawList(["a", "b", "c", "d"]);
  await leaveFrom("b");
  drawn.unmount();
  drawList(["a", "b", "c", "d"], undefined, false, { ids: ["a", "c", "d"], ms: 150 });
  await screen.findByText("Elsewhere");
  await back();
  expect(document.activeElement).toBe(screen.getByText("b"));
  const leave = screen.getByRole("button", { name: "Leave" });
  act(() => leave.focus());
  await waitFor(() => expect(screen.queryByText("b")).toBeNull());
  await Bun.sleep(100);
  expect(document.activeElement).toBe(leave);
});

test("a control the reader moves the focus to while the list is still to be drawn keeps it when the rows come", async () => {
  const drawn = drawList(["a", "b", "c", "d"]);
  await leaveFrom("b");
  drawn.unmount();
  drawList(["a", "b", "c", "d"], undefined, false, undefined, 100);
  await screen.findByText("Elsewhere");
  await back();
  await screen.findByText("Loading");
  const open = screen.getByRole("button", { name: "Open" });
  act(() => open.focus());
  await screen.findByText("b");
  await Bun.sleep(50);
  expect(document.activeElement).toBe(open);
});

test("a focus that fell to the page's main while the list was still to be drawn leaves the row to take it when the rows come", async () => {
  const drawn = drawList(["a", "b", "c", "d"]);
  await leaveFrom("b");
  drawn.unmount();
  drawList(["a", "b", "c", "d"], undefined, false, undefined, 100);
  await screen.findByText("Elsewhere");
  await back();
  act(() => screen.getByRole("main").focus());
  await screen.findByText("b");
  await waitFor(() => expect(document.activeElement).toBe(screen.getByText("b")));
});
