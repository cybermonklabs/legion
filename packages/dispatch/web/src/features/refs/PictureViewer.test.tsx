import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { act, type RenderResult, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { openPictureLightbox, PictureViewerHost } from "./PictureViewer";

const makeElement = document.createElement.bind(document);
let fails = false;
let made: Mock<typeof document.createElement>;
let logged: Mock<typeof console.error>;
let view: RenderResult;

beforeEach(() => {
  fails = false;
  logged = quietConsoleError();
  made = spyOn(document, "createElement").mockImplementation(
    (name: string, options?: ElementCreationOptions) => {
      if (fails && name === "img") throw new Error("this window draws no picture");
      return makeElement(name, options);
    }
  );
  view = render(
    <main>
      <button type="button">The page</button>
      <PictureViewerHost />
    </main>
  );
});

afterEach(() => {
  view.unmount();
  made.mockRestore();
  logged.mockRestore();
});

function open(src: string) {
  act(() => {
    openPictureLightbox(src, src);
  });
}

function shown(): (string | null)[] {
  return [...document.querySelectorAll('[data-testid="picture-lightbox"] img')].map((picture) =>
    picture.getAttribute("src")
  );
}

test("a picture that cannot be drawn says so above the page, and the next picture opens at once", () => {
  const page = view.container.innerHTML;
  const control = screen.getByRole("button", { name: "The page" });
  control.focus();
  fails = true;
  open("/first.png");

  const message = screen.getByRole("alert");
  expect(message).toHaveTextContent("Something went wrong in the picture.");
  expect(message).toHaveTextContent("this window draws no picture");
  expect(message).toHaveClass("fixed");
  expect(message, "a message that scrolls is no Tab stop of its own").toHaveAttribute(
    "tabindex",
    "-1"
  );
  expect(view.container.innerHTML, "the page stands as it stood").toBe(page);
  expect(control).toHaveFocus();

  open("/second.png");
  expect(screen.getByRole("alert")).toHaveTextContent("Something went wrong in the picture.");
  expect(shown()).toEqual([]);

  fails = false;
  open("/second.png");
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  expect(shown()).toEqual(["/second.png"]);
});

test("Dismiss takes the message of a picture that cannot be drawn away, and a picture opens after it", async () => {
  const user = userEvent.setup();
  fails = true;
  open("/first.png");
  const drawnInPage: (string | null)[] = [];
  const watcher = new MutationObserver((records) => {
    for (const { addedNodes } of records) {
      drawnInPage.push(...[...addedNodes].map((node) => node.textContent));
    }
  });
  watcher.observe(view.container, { childList: true, subtree: true });

  await user.click(within(screen.getByRole("alert")).getByRole("button", { name: "Dismiss" }));
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  expect(shown()).toEqual([]);
  expect(drawnInPage, "the message never goes through the page").toEqual([]);
  watcher.disconnect();

  fails = false;
  open("/first.png");
  expect(shown()).toEqual(["/first.png"]);
});
