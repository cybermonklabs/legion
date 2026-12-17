import { afterEach, expect, spyOn, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Link, useLocation, useNavigate } from "react-router-dom";

import {
  requireBuildReload,
  requireEventReload,
  requireNewerBuild,
} from "../../api/event-compatibility";
import { writeStorage } from "../writes/write-storage";
import { KEEPS_ITS_EDITS } from "./DeploymentResilience";
import { DeploymentRouter } from "./DeploymentRouter";

/** Where the app is, two links within it, a button that moves by code, and one that writes the
 *  page's own state into its address (a replace), as the app's pages do. */
function Pages(): React.ReactNode {
  const location = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <output aria-label="Page">{`${location.pathname}${location.search}`}</output>
      <Link to="/issues/ACME-1">First issue</Link>
      <Link to="/issues/ACME-2">Second issue</Link>
      <button onClick={() => navigate("/inbox")} type="button">
        Inbox
      </button>
      <button
        onClick={() => navigate("/broadcasts/b-1", { state: { excluded: ["agent-a"] } })}
        type="button"
      >
        Broadcast sent
      </button>
      <button onClick={() => navigate("?status=closed", { replace: true })} type="button">
        Closed only
      </button>
    </>
  );
}

afterEach(() => {
  window.history.replaceState(null, "", "/");
});

/** The router as the page mounts it, around `Pages`, with every reload the page asks for held. */
function renderPages() {
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const view = render(
    <DeploymentRouter>
      <Pages />
    </DeploymentRouter>
  );
  return {
    reload,
    page: () => screen.getByRole("status", { name: "Page" }).textContent,
    [Symbol.dispose]() {
      view.unmount();
      reload.mockRestore();
    },
  };
}

// Until the page knows a newer build exists, moving between its pages stays inside it; once it does
// - Dispatch's update_available, the build check on focus, or its own build retired - the next move
// loads the page it goes to in full, from the build Dispatch serves now, by a link or by code alike,
// and the old page draws nothing of it first.
test("a navigation after a newer build is known is a full page load, and one before it is not", async () => {
  const user = userEvent.setup();
  using pages = renderPages();

  await user.click(screen.getByRole("link", { name: "First issue" }));
  expect(pages.page()).toBe("/issues/ACME-1");
  expect(pages.reload).not.toHaveBeenCalled();

  act(() => requireNewerBuild());
  await user.click(screen.getByRole("link", { name: "Second issue" }));
  expect(pages.reload).toHaveBeenCalledTimes(1);
  expect(window.location.pathname).toBe("/issues/ACME-2");
  expect(pages.page()).toBe("/issues/ACME-1");
});

test("a navigation by code after the page's build is retired is a full page load", async () => {
  const user = userEvent.setup();
  using pages = renderPages();

  act(() => requireBuildReload());
  await user.click(screen.getByRole("button", { name: "Inbox" }));
  expect(pages.reload).toHaveBeenCalledTimes(1);
  expect(window.location.pathname).toBe("/inbox");
  expect(pages.page()).toBe("/");
});

// A replace writes the page's own state into its address - a filter, a pane - rather than moving to
// another page, and the app makes one from an effect with no press at all, so it stays in the app
// after a newer build is known: neither a load nor a reload.
test("a replace after a newer build is known stays in the app", async () => {
  const user = userEvent.setup();
  using pages = renderPages();

  act(() => requireNewerBuild());
  await user.click(screen.getByRole("button", { name: "Closed only" }));
  expect(pages.page()).toBe("/?status=closed");
  expect(pages.reload).not.toHaveBeenCalled();
});

// A newer server's event this build cannot read says a newer build exists, not that it is the one
// every process serves: during a roll a full load could land on either, so the move stays in-app.
test("an event this build cannot read leaves navigation in the app", async () => {
  const user = userEvent.setup();
  using pages = renderPages();

  act(() => requireEventReload());
  await user.click(screen.getByRole("link", { name: "First issue" }));
  expect(pages.page()).toBe("/issues/ACME-1");
  expect(pages.reload).not.toHaveBeenCalled();
});

// A full load throws away what the page holds that no store keeps, so where it holds such a thing
// - typed text in a field, an open dialog, a write still out - the move stays in the app, as it
// does before any newer build is known, and the page's notice still offers Reload.
test("a navigation stays in the app while the page holds typed text or a write still out", async () => {
  const user = userEvent.setup();
  using pages = renderPages();
  act(() => requireNewerBuild());

  const field = document.createElement("textarea");
  field.value = "A reply in progress";
  document.body.append(field);
  try {
    await user.click(screen.getByRole("link", { name: "First issue" }));
  } finally {
    field.remove();
  }
  expect(pages.page()).toBe("/issues/ACME-1");

  writeStorage().keepNothing({
    key: "write-out",
    presentation: "indicator",
    state: { status: "sending" },
  });
  try {
    await user.click(screen.getByRole("link", { name: "Second issue" }));
  } finally {
    writeStorage().forget("write-out");
  }
  expect(pages.page()).toBe("/issues/ACME-2");
  expect(pages.reload).not.toHaveBeenCalled();
});

// A document's editor region holds the stored document, so it is text a reload would draw again:
// where the page keeps the reader's edits of it in this browser (`KEEPS_ITS_EDITS`), as the
// document editor does once its store opens, a full load loses nothing and the move loads in full.
// An editor region whose edits no store keeps holds what a reload would lose, and the move stays.
test("a document editor whose edits the browser keeps lets the navigation load in full, and one without stays", async () => {
  const user = userEvent.setup();
  using pages = renderPages();
  act(() => requireNewerBuild());

  const unkept = document.createElement("div");
  unkept.setAttribute("contenteditable", "true");
  unkept.textContent = "A paragraph of the document";
  document.body.append(unkept);
  try {
    await user.click(screen.getByRole("link", { name: "First issue" }));
  } finally {
    unkept.remove();
  }
  expect(pages.page()).toBe("/issues/ACME-1");
  expect(pages.reload).not.toHaveBeenCalled();

  const kept = document.createElement("article");
  kept.setAttribute(KEEPS_ITS_EDITS, "true");
  const region = document.createElement("div");
  region.setAttribute("contenteditable", "true");
  region.textContent = "A paragraph of the document";
  kept.append(region);
  document.body.append(kept);
  try {
    await user.click(screen.getByRole("link", { name: "Second issue" }));
  } finally {
    kept.remove();
  }
  expect(pages.reload).toHaveBeenCalledTimes(1);
  expect(window.location.pathname).toBe("/issues/ACME-2");
});

// Back and Forward after a newer build is known load the entry they reach in full too: the browser
// has already moved to its address, so the page reloads there.
test("Back after a newer build is known reloads the entry it reaches", async () => {
  const user = userEvent.setup();
  using pages = renderPages();
  await user.click(screen.getByRole("link", { name: "First issue" }));

  act(() => requireNewerBuild());
  const popped = Promise.withResolvers<void>();
  window.addEventListener("popstate", () => popped.resolve(), { once: true });
  await act(async () => {
    window.history.back();
    await popped.promise;
  });
  expect(pages.reload).toHaveBeenCalledTimes(1);
  expect(pages.page()).toBe("/issues/ACME-1");
});

// A move that carries state - a broadcast's left-out agents, which only the navigation holds -
// keeps it across the full load: the entry is pushed with its state and reloaded, as the browser
// keeps an entry's state across a reload, and the old page draws nothing of the new one first.
test("a navigation that carries state after a newer build is known reloads the entry it pushed, state and all", async () => {
  const user = userEvent.setup();
  using pages = renderPages();

  act(() => requireNewerBuild());
  await user.click(screen.getByRole("button", { name: "Broadcast sent" }));
  expect(pages.reload).toHaveBeenCalledTimes(1);
  expect(window.location.pathname).toBe("/broadcasts/b-1");
  expect((window.history.state as { usr?: unknown } | null)?.usr).toEqual({
    excluded: ["agent-a"],
  });
  expect(pages.page()).toBe("/");
});

// A step back or forward between two entries of one page that differ only by their anchor - a skip
// link, a heading's link - moves to no other page, so it stays in the app.
test("a step between two anchors of one page after a newer build is known stays in the app", async () => {
  const user = userEvent.setup();
  using pages = renderPages();
  await user.click(screen.getByRole("link", { name: "First issue" }));
  window.history.pushState(window.history.state, "", "/issues/ACME-1#comments");

  act(() => requireNewerBuild());
  const popped = Promise.withResolvers<void>();
  window.addEventListener("popstate", () => popped.resolve(), { once: true });
  await act(async () => {
    window.history.back();
    await popped.promise;
  });
  expect(pages.reload).not.toHaveBeenCalled();
  expect(pages.page()).toBe("/issues/ACME-1");
});
