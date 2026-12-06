import { afterEach, expect, mock, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";
import { type ComponentType, lazy, type ReactNode, useEffect } from "react";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { LaterPart } from "./later-parts";
import { preloadable } from "./preloadable";

// A shell part whose code loads apart from the entry (dispatch://INFRA-2918, the architect's
// (d)): drawn from its first open, and opened once its code is in, under a boundary of its own.

afterEach(cleanup);

/** How many times a part has mounted. */
let mounts = 0;

/** A part as the shell's are: nothing while closed, a dialog while open. */
function Part({ open }: { open: boolean }): ReactNode {
  useEffect(() => {
    mounts += 1;
  }, []);
  return open ? <div aria-label="Part" role="dialog" /> : null;
}

/** A part's code, which arrives when the row says (`arrive`), or fails (`fail`); `settled` is
 *  the read once it has done either. */
function partCode() {
  const code = Promise.withResolvers<{ default: ComponentType<{ open: boolean }> }>();
  const read = mock(() => code.promise);
  return {
    arrive: () => code.resolve({ default: Part }),
    fail: () => code.reject(new Error("the part's chunk did not load")),
    Lazy: lazy(preloadable(read).load),
    read,
    settled: code.promise.then(
      () => undefined,
      () => undefined
    ),
  };
}

/** The shell around one part, open while `open`. */
function Shell({ Lazy, open }: { Lazy: ComponentType<{ open: boolean }>; open: boolean }) {
  return (
    <>
      <p>the shell</p>
      <LaterPart region="the part" shown={open}>
        <Lazy open={open} />
      </LaterPart>
    </>
  );
}

test("a later part asks for no code until it is first opened; opened before its code is in, it opens once the code arrives, and closed, it stays mounted", async () => {
  mounts = 0;
  const part = partCode();
  const view = render(<Shell Lazy={part.Lazy} open={false} />);
  expect(part.read).not.toHaveBeenCalled();

  view.rerender(<Shell Lazy={part.Lazy} open />);
  expect(part.read).toHaveBeenCalledTimes(1);
  expect(screen.queryByRole("dialog", { name: "Part" })).toBeNull();
  expect(screen.getByText("the shell")).toBeInTheDocument();

  await act(async () => part.arrive());
  expect(screen.getByRole("dialog", { name: "Part" })).toBeInTheDocument();

  view.rerender(<Shell Lazy={part.Lazy} open={false} />);
  expect(screen.queryByRole("dialog", { name: "Part" })).toBeNull();
  view.rerender(<Shell Lazy={part.Lazy} open />);
  expect(screen.getByRole("dialog", { name: "Part" })).toBeInTheDocument();
  expect(mounts).toBe(1);
  expect(part.read).toHaveBeenCalledTimes(1);
});

test("a later part whose code fails to load says so in its own region, and the rest of the shell stays", async () => {
  quietConsoleError();
  const part = partCode();
  render(<Shell Lazy={part.Lazy} open />);
  await act(async () => {
    part.fail();
    await part.settled;
  });
  expect(screen.getByRole("alert")).toHaveTextContent("Something went wrong in the part.");
  expect(screen.getByText("the shell")).toBeInTheDocument();
});
