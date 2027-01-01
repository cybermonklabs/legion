import { afterEach, expect, test } from "bun:test";

import { NOTICE_CLASS } from "./layers";
import { holdModal, innermostModal, moveAcrossModal } from "./modals";

const release: (() => void)[] = [];

afterEach(() => {
  for (const close of release.splice(0)) close();
  document.body.innerHTML = "";
});

function byId(id: string): HTMLElement {
  const element = document.getElementById(id);
  if (element === null) throw new Error(`no element ${id}`);
  return element;
}

function open(id: string): HTMLElement {
  release.push(holdModal(byId(id)));
  return byId(id);
}

test("of two dialogs side by side the one opened last is the innermost", () => {
  document.body.innerHTML = '<div id="rename"></div><div id="move"></div>';
  open("move");
  const last = open("rename");
  expect(innermostModal()).toBe(last);
});

test("a dialog inside another is the innermost, whichever registers first", () => {
  document.body.innerHTML = '<div id="outer"><div id="inner"></div></div>';
  const inner = open("inner");
  open("outer");
  expect(innermostModal()).toBe(inner);
});

const PASSED_OVER = {
  "a control out of the Tab order": '<button tabindex="-1">Beside</button>',
  "a control that is not visible": '<button style="visibility: hidden">Beside</button>',
  "a control in a part that is not drawn":
    '<div style="display: none"><button>Beside</button></div>',
  "a disabled control with a tabindex": '<button disabled tabindex="0">Beside</button>',
  "a control in an inert part": "<div inert><button>Beside</button></div>",
};

for (const [what, beside] of Object.entries(PASSED_OVER)) {
  test(`Tab out of a dialog and back into it passes over ${what}`, () => {
    document.body.innerHTML = `<div id="modal">${beside}<button id="save">Save</button>${beside}</div>
      <div class="z-(--layer-notice)">${beside}<button id="retry">Retry</button>${beside}</div>`;
    const modal = open("modal");
    expect(moveAcrossModal(modal, byId("save"), false)).toBe(true);
    expect(document.activeElement?.id).toBe("retry");
    expect(moveAcrossModal(modal, byId("retry"), false)).toBe(true);
    expect(document.activeElement?.id).toBe("save");
  });
}

test("a refused button keeps its place in the Tab order", () => {
  document.body.innerHTML = `<div id="modal"><button id="save">Save</button></div>
    <div class="z-(--layer-notice)"><button aria-disabled="true" id="retry">Retry</button></div>`;
  const modal = open("modal");
  byId("save").focus();
  expect(moveAcrossModal(modal, byId("save"), false)).toBe(true);
  expect(document.activeElement?.id).toBe("retry");
});

test("a group of radios is one stop: the checked one, else the end that Tab comes from", () => {
  const radios = (checked: string) =>
    ["a", "b", "c"]
      .map((id) => `<input ${id === checked ? "checked" : ""} id="${id}" name="when" type="radio">`)
      .join("");
  for (const [checked, forwards, backwards] of [
    ["b", "b", "b"],
    ["", "a", "c"],
  ] as const) {
    document.body.innerHTML = `<div id="modal"><button id="save">Save</button></div>
      <div class="z-(--layer-notice)">${radios(checked)}</div>`;
    const modal = open("modal");
    byId("save").focus();
    moveAcrossModal(modal, byId("save"), false);
    expect(document.activeElement?.id).toBe(forwards);
    moveAcrossModal(modal, byId(forwards), false);
    expect(document.activeElement?.id).toBe("save");
    moveAcrossModal(modal, byId("save"), true);
    expect(document.activeElement?.id).toBe(backwards);
    for (const close of release.splice(0)) close();
  }
});

test("Tab goes on from a control that is out of the Tab order to the stop beside its place", () => {
  document.body.innerHTML = `<div id="modal"><button id="cancel">Cancel</button>
      <button id="middle" tabindex="-1">Middle</button><button id="retype">Retype</button>
      <button aria-disabled="true" id="save" tabindex="-1">Save</button></div>
    <div class="z-(--layer-notice)"><button id="retry">Retry</button></div>`;
  const modal = open("modal");
  const from = (id: string, backwards: boolean) => {
    byId(id).focus();
    return [moveAcrossModal(modal, byId(id), backwards), document.activeElement?.id];
  };
  expect(from("save", false)).toEqual([true, "retry"]);
  expect(from("save", true)).toEqual([false, "save"]);
  expect(from("middle", false)).toEqual([false, "middle"]);
  expect(from("middle", true)).toEqual([false, "middle"]);
  byId("cancel").tabIndex = -1;
  expect(from("cancel", true)).toEqual([true, "retry"]);
});

test("Tab at an end of a dialog with nothing above it goes to the other end at once", () => {
  document.body.innerHTML = `<div id="modal"><button id="name">Name</button>
    <button id="cancel">Cancel</button><button id="save">Save</button></div>`;
  const modal = open("modal");
  const from = (id: string, backwards: boolean) => {
    byId(id).focus();
    return [moveAcrossModal(modal, byId(id), backwards), document.activeElement?.id];
  };
  expect(from("save", false)).toEqual([true, "name"]);
  expect(from("name", true)).toEqual([true, "save"]);
  expect(from("cancel", false)).toEqual([false, "cancel"]);
  expect(from("cancel", true)).toEqual([false, "cancel"]);
});

test("Shift+Tab from the dialog itself goes to its last stop at once, also with a notice above it", () => {
  document.body.innerHTML = `
    <div id="notice" class="${NOTICE_CLASS}"><button>Dismiss</button></div>
    <div id="modal" tabindex="-1"><button>Cancel</button><button>Create</button></div>
    <button>Behind</button>`;
  const modal = byId("modal");
  modal.focus();
  expect(moveAcrossModal(modal, modal, true)).toBe(true);
  expect(document.activeElement?.textContent).toBe("Create");
});

test("a popup opened from a dialog keeps its own Tab, and a notice beside it stays in the ring", () => {
  document.body.innerHTML = `<div id="modal"><button id="view">View</button></div>
    <div class="z-(--layer-popup-in-modal)"><div data-anchored-panel><button id="choice">Newest</button></div></div>
    <div class="z-(--layer-notice)"><button id="retry">Retry</button></div>`;
  const modal = open("modal");
  byId("choice").focus();
  for (const backwards of [false, true]) {
    expect(moveAcrossModal(modal, byId("choice"), backwards)).toBe(false);
    expect(document.activeElement?.id).toBe("choice");
  }
  expect(moveAcrossModal(modal, byId("view"), false)).toBe(true);
  expect(document.activeElement?.id).toBe("retry");
});

const OUT_OF_REACH = {
  "not visible": 'style="visibility: hidden"',
  "out of the Tab order": 'tabindex="-1"',
};

for (const [what, attribute] of Object.entries(OUT_OF_REACH)) {
  for (const place of ["first", "last", "checked"]) {
    test(`the stop of a group is a radio that Tab can reach when its ${place} one is ${what}`, () => {
      const away = `<input ${place === "checked" ? "checked" : ""} ${attribute} id="away" name="when" type="radio">`;
      const now = '<input id="now" name="when" type="radio">';
      document.body.innerHTML = `<div id="modal"><button id="save">Save</button></div>
        <div class="z-(--layer-notice)">${place === "last" ? now + away : away + now}</div>`;
      const modal = open("modal");
      for (const backwards of [false, true]) {
        byId("save").focus();
        moveAcrossModal(modal, byId("save"), backwards);
        expect(document.activeElement?.id).toBe("now");
      }
    });
  }
}

test("a control that does not take the focus is passed over", () => {
  document.body.innerHTML = `<div id="modal"><button id="save">Save</button></div>
    <div class="z-(--layer-notice)"><button id="refuses">Refuses</button><button id="retry">Retry</button></div>`;
  const modal = open("modal");
  byId("refuses").focus = () => undefined;
  byId("save").focus();
  expect(moveAcrossModal(modal, byId("save"), false)).toBe(true);
  expect(document.activeElement?.id).toBe("retry");
});
