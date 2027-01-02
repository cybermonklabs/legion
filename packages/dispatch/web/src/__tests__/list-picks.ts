import { screen, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

export function textBoxes(): Element[] {
  return [
    ...document.querySelectorAll('input[type="search"], input[type="text"], input:not([type])'),
  ];
}

function controlledBy(control: Element, missing: string): HTMLElement {
  const id = control.getAttribute("aria-controls");
  const element = id === null ? null : document.getElementById(id);
  if (element === null) throw new Error(missing);
  return element;
}

export function listOf(box: Element): HTMLElement {
  return controlledBy(box, "the text box names no list");
}

export function panelOf(trigger: Element): HTMLElement {
  return controlledBy(trigger, "the trigger names no open list");
}

export function pickNamed(label: string): RegExp {
  return new RegExp(`^${label.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}(?: |$)`);
}

export async function openList(user: UserEvent, label: string): Promise<HTMLElement> {
  await user.click(screen.getByRole("button", { name: pickNamed(label) }));
  return screen.findByRole("listbox", { name: `${label} options` });
}

export function rows(list: HTMLElement): string[] {
  return within(list)
    .getAllByRole("option")
    .map((option) => {
      const tick = option.querySelector('svg[data-icon="check"]') === null ? "" : "✓";
      const words = option.textContent ?? "";
      const key = option.getAttribute("aria-keyshortcuts");
      return `${tick}${key === null ? words : words.slice(0, -key.length)}`;
    });
}

export function valuedRows(list: HTMLElement): { picked: string[]; rows: string[][] } {
  if (!list.id.endsWith("-options")) throw new Error(`the list ${list.id} is no shared list`);
  const prefix = `${list.id.slice(0, -"-options".length)}-option-`;
  const options = within(list).getAllByRole("option");
  const rowValue = (option: HTMLElement) => {
    if (!option.id.startsWith(prefix)) {
      throw new Error(`the row ${option.textContent} carries no value in its id`);
    }
    return decodeURIComponent(option.id.slice(prefix.length));
  };
  return {
    picked: options
      .filter((option) => option.getAttribute("aria-selected") === "true")
      .map(rowValue),
    rows: options.map((option) => [rowValue(option), option.textContent ?? ""]),
  };
}

export function optionNames(list: HTMLElement): string[] {
  return within(list)
    .getAllByRole("option")
    .map((option) => option.getAttribute("aria-label") ?? option.textContent ?? "");
}

export async function pick(user: UserEvent, label: string, name: string): Promise<void> {
  const list = await openList(user, label);
  await user.click(await within(list).findByRole("option", { name }));
}

export async function pickFromLabelled(
  user: UserEvent,
  label: string,
  name: string
): Promise<void> {
  const trigger = await screen.findByLabelText(label);
  await user.click(trigger);
  await user.click(within(panelOf(trigger)).getByRole("option", { name }));
}

export async function openVersions(user: UserEvent, shown: number): Promise<HTMLElement> {
  await user.click(screen.getByRole("button", { name: `Version ${shown}` }));
  return screen.findByRole("listbox", { name: "Version options" });
}

export async function pickVersion(user: UserEvent, shown: number, version: number): Promise<void> {
  const list = await openVersions(user, shown);
  await user.click(within(list).getByRole("option", { name: `Version ${version}` }));
}
