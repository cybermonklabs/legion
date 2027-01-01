import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { EarlyPopoverPopup } from "./EarlyPopoverPopup";
import { ModalPortal } from "./layers";
import { Popover, PopoverPopup, PopoverTrigger } from "./Popover";

const classesOf = (name: string) => [...screen.getByRole("dialog", { name }).classList];

test("the early popup has every class of the popup it stands for", async () => {
  render(
    <>
      <Popover defaultOpen>
        <PopoverTrigger>Edit</PopoverTrigger>
        <PopoverPopup aria-label="Late" className="w-64" />
      </Popover>
      <EarlyPopoverPopup aria-label="Early" className="w-64" role="dialog" />
    </>
  );
  await act(async () => {});
  expect(classesOf("Early")).toEqual(expect.arrayContaining(classesOf("Late")));
});

test("the early popup of a modal is drawn in the modal, above it", () => {
  const modal = document.createElement("div");
  document.body.append(modal);
  render(
    <ModalPortal.Provider value={{ container: modal }}>
      <EarlyPopoverPopup aria-label="Early" role="dialog" />
    </ModalPortal.Provider>
  );
  expect(modal.contains(screen.getByRole("dialog", { name: "Early" }))).toBe(true);
  expect(classesOf("Early")).toContain("z-(--layer-popup-in-modal)");
  modal.remove();
});

test("the early popup draws nothing while it waits for its button", () => {
  render(<EarlyPopoverPopup aria-label="Early" role="dialog" waits />);
  expect(screen.queryByRole("dialog")).toBeNull();
});
