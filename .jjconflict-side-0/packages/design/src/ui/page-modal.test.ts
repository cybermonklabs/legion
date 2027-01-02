import { afterEach, expect, test } from "bun:test";

import { holdModal } from "./modals";
import { holdPageModal } from "./page-modal";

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

function read(...ids: string[]): string[] {
  return ids.filter((id) => byId(id).closest('[aria-hidden="true"]') === null);
}

const PAGE = `
  <header id="header"></header>
  <main>
    <article id="article"><button id="edit">Edit</button></article>
    <aside id="details"><button id="close">Close</button></aside>
    <section><form id="rename"></form><p id="beside-rename"></p></section>
  </main>
  <footer aria-hidden="true" id="footer"></footer>`;

test("a modal that stays in the page is all that is read until it closes", () => {
  document.body.innerHTML = PAGE;
  const close = holdPageModal(byId("details"));
  expect(read("header", "article", "edit", "details", "close", "rename", "footer")).toEqual([
    "details",
    "close",
  ]);
  close();
  expect(read("header", "article", "edit", "details", "rename", "footer")).toEqual([
    "header",
    "article",
    "edit",
    "details",
    "rename",
  ]);
});

test("only what the modal itself hid is marked as behind it, and nothing once it closes", () => {
  document.body.innerHTML = PAGE;
  const close = holdPageModal(byId("details"));
  const marked = () =>
    ["header", "article", "details", "footer"].filter((id) =>
      byId(id).hasAttribute("data-behind-modal")
    );
  expect(marked()).toEqual(["header", "article"]);
  close();
  expect(marked()).toEqual([]);
});

test("the page's live notices and the modal's open popups are still read", () => {
  document.body.innerHTML = `${PAGE}
    <div id="corner"><div aria-live="polite" id="notice"></div><p id="beside-notice"></p></div>
    <div id="portal"><div data-anchored-panel id="open"></div></div>
    <div data-closed><div data-anchored-panel id="closed"></div></div>`;
  release.push(holdPageModal(byId("details")));
  expect(read("details", "article", "notice", "beside-notice", "open", "closed")).toEqual([
    "details",
    "notice",
    "open",
  ]);
});

test("a second modal in a part the first one hid is read, and then the first one again", () => {
  document.body.innerHTML = PAGE;
  release.push(holdPageModal(byId("details")));
  const close = holdPageModal(byId("rename"));
  expect(read("header", "details", "rename", "beside-rename")).toEqual(["rename"]);
  close();
  expect(read("header", "details", "rename", "beside-rename")).toEqual(["details"]);
});

test("a dialog drawn over the page's modal is still read when a third one closes", () => {
  document.body.innerHTML = `${PAGE}<div id="popup"><form id="third"></form></div>`;
  release.push(holdPageModal(byId("details")), holdModal(byId("popup")));
  holdPageModal(byId("third"))();
  expect(read("header", "details", "popup", "third")).toEqual(["details", "popup", "third"]);
});

test("a dialog that was away while the page's modal opened is read when it comes back over it", () => {
  document.body.innerHTML = `${PAGE}<div id="popup"></div>`;
  const leave = holdModal(byId("popup"));
  const close = holdPageModal(byId("details"));
  leave();
  expect(read("header", "details", "popup")).toEqual(["details"]);
  release.push(holdModal(byId("popup")));
  expect(read("header", "details", "popup")).toEqual(["details", "popup"]);
  close();
  expect(read("header", "details", "popup")).toEqual(["header", "details", "popup"]);
});

test("a dialog that was open before the page's modal is not read, and neither is a popup around the modal", () => {
  document.body.innerHTML = `${PAGE}
    <div data-anchored-panel id="under"></div>
    <div data-anchored-panel id="around"><p id="beside"></p><form id="inside"></form></div>`;
  release.push(holdModal(byId("under")), holdPageModal(byId("inside")));
  expect(read("details", "under", "beside", "inside")).toEqual(["inside"]);
});

test("nothing inside an editor is changed, whether the modal stands in it or beside it", () => {
  document.body.innerHTML = `<header id="header"></header>
    <div contenteditable="true" id="editor"><p id="words"></p>
      <div contenteditable="false" id="block"><p aria-live="polite" id="note"></p><form id="decline"></form></div>
    </div>
    <form id="search"></form>`;
  const editor = byId("editor");
  const before = editor.innerHTML;
  const close = holdPageModal(byId("search"));
  expect(read("header", "editor", "note", "search")).toEqual(["search"]);
  expect(editor.innerHTML).toBe(before);
  close();
  release.push(holdPageModal(byId("decline")));
  expect(read("header", "words", "decline", "search")).toEqual(["words", "decline"]);
  expect(editor.innerHTML).toBe(before);
});

test("a part that another dialog uncovers as it closes stays hidden behind the modal", async () => {
  document.body.innerHTML = PAGE;
  byId("header").setAttribute("aria-hidden", "true");
  const close = holdPageModal(byId("details"));
  byId("header").removeAttribute("aria-hidden");
  await Promise.resolve();
  expect(read("header", "details")).toEqual(["details"]);
  close();
  expect(read("header", "details")).toEqual(["header", "details"]);
});
