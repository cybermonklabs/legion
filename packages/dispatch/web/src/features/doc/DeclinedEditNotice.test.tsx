/**
 * The status corner's notice of an edit the document editor declined. The editor reports a
 * declined whole-block deletion (at its dispatch or its cut guard) or move (by the outline keys,
 * the handle's buttons or its drag) once to `onEditDeclined`, and each local edit that applied to
 * `onLocalEdit`, and reports nothing for a structural edit it declines, a trial apply, a remote
 * update, an undo, a caret move, a blur or another reader's cursor
 * (`packages/proof-editor/tests/content-shapes.test.ts`). Each row here drives the notice
 * through those two callbacks as `ProofDocument` wires them, and through an editor's teardown.
 */

import { afterEach, expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { DeclinedEditNotice, declinedEditWords } from "./DeclinedEditNotice";
import { clearDeclinedEdit, noteDeclinedEdit } from "./declined-edit";
import type { EditDeclined } from "./editor";

/** The callbacks a document view hands its editor, and the teardown that clears its notice. */
interface DocumentView {
  onEditDeclined(edit: EditDeclined): void;
  onLocalEdit(): void;
  destroyed(): void;
}

/** A document view's callbacks and teardown, as `ProofDocument` wires them. */
function documentView(): DocumentView {
  const owner = {};
  return {
    onEditDeclined: (edit: EditDeclined) => act(() => noteDeclinedEdit(owner, edit)),
    onLocalEdit: () => act(() => clearDeclinedEdit(owner)),
    destroyed: () => act(() => clearDeclinedEdit(owner)),
  };
}

const DELETION: EditDeclined = { kind: "deletion", node: "requirement" };
const MOVE: EditDeclined = { kind: "move", node: "check" };

function notice(): HTMLElement {
  return screen.getByTestId("declined-edit");
}

const views: DocumentView[] = [];

function view(): DocumentView {
  const made = documentView();
  views.push(made);
  return made;
}

afterEach(() => {
  for (const made of views.splice(0)) made.destroyed();
});

test("the notice is one status element, mounted and empty while nothing is declined, and that same node gains the reason", () => {
  render(<DeclinedEditNotice />);
  const element = notice();
  expect(element.getAttribute("role")).toBe("status");
  expect(element.textContent).toBe("");
  view().onEditDeclined(DELETION);
  expect(notice()).toBe(element);
  expect(element.textContent).toBe(declinedEditWords(DELETION));
});

for (const [event, edit] of [
  ["a whole-block deletion is declined at the view's dispatch", DELETION],
  ["a whole-block cut is declined by the cut guard", DELETION],
  ["an outline move is refused by its probe", MOVE],
] as const) {
  test(`with no notice shown, ${event}: the notice says its reason`, () => {
    render(<DeclinedEditNotice />);
    view().onEditDeclined(edit);
    expect(notice().textContent).toBe(declinedEditWords(edit));
  });
}

for (const event of [
  "a structural edit inside the block is declined",
  "a trial apply that nobody dispatches is declined",
]) {
  test(`with no notice shown, ${event}: no notice, since the editor reports nothing`, () => {
    render(<DeclinedEditNotice />);
    view();
    expect(notice().textContent).toBe("");
  });
}

test("a reason shown goes at the next local edit of its view", () => {
  render(<DeclinedEditNotice />);
  const document = view();
  document.onEditDeclined(DELETION);
  document.onLocalEdit();
  expect(notice().textContent).toBe("");
});

test("a second declined deletion or move shows that edit's reason, once", () => {
  render(<DeclinedEditNotice />);
  const document = view();
  document.onEditDeclined(DELETION);
  document.onEditDeclined(MOVE);
  expect(notice().textContent).toBe(declinedEditWords(MOVE));
  document.onEditDeclined(MOVE);
  expect(notice().textContent).toBe(declinedEditWords(MOVE));
});

for (const event of [
  "a remote update applies",
  "an undo of another edit applies",
  "the caret moves",
  "the editor loses focus",
  "another reader's cursor moves",
]) {
  test(`a reason shown stays when ${event}, since the editor reports no local edit for it`, () => {
    render(<DeclinedEditNotice />);
    view().onEditDeclined(DELETION);
    expect(notice().textContent).toBe(declinedEditWords(DELETION));
  });
}

test("a reason shown goes when the editor whose decline it shows is destroyed", () => {
  render(<DeclinedEditNotice />);
  const document = view();
  document.onEditDeclined(DELETION);
  document.destroyed();
  expect(notice().textContent).toBe("");
});

test("a reason shown stays when another editor is destroyed or edited", () => {
  render(<DeclinedEditNotice />);
  const document = view();
  const other = view();
  document.onEditDeclined(DELETION);
  other.onLocalEdit();
  other.destroyed();
  expect(notice().textContent).toBe(declinedEditWords(DELETION));
});

test("each type's sentence names the block", () => {
  expect(declinedEditWords({ kind: "deletion", node: "requirement" })).toBe(
    "This requirement has a list or other content that this version of Dispatch can show but not create. A deletion here could not be undone. To delete it, use the API or replace the document's Markdown."
  );
  expect(declinedEditWords({ kind: "move", node: "requirement" })).toBe(
    "This section holds a requirement with a list or other content that this version of Dispatch can show but not create, so this version cannot move the section. To move it, use the API or replace the document's Markdown."
  );
  for (const [node, words] of [
    ["check", "check"],
    ["plan_task", "plan task"],
    ["reading", "reading"],
  ] as const) {
    expect(declinedEditWords({ kind: "deletion", node })).toStartWith(`This ${words} has a list`);
    expect(declinedEditWords({ kind: "move", node })).toStartWith(
      `This section holds a ${words} with a list`
    );
  }
});
