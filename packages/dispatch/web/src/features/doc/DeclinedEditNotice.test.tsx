/**
 * The status corner's notice of an edit the document editor declined. The editor reports a
 * declined whole-block deletion (at its dispatch or its cut guard) or move (by the outline keys,
 * the handle's buttons or its drag), and an Undo or Redo it declines whole, once to
 * `onEditDeclined`, and each local edit that applied to `onLocalEdit`, and reports nothing for a
 * structural edit it declines, a trial apply, a remote update, an Undo or Redo that applied, a
 * caret move, a blur or another reader's cursor (`packages/proof-editor/tests/content-shapes.test.ts`,
 * `packages/proof-editor/tests/held-undo.test.ts`). A connection whose backstop kept the page's
 * edits from the server says so through the same notice (`onBackstopTripped`, settled by
 * `ProofDocument`). Each row here drives the notice through those callbacks as `ProofDocument`
 * wires them, and through an editor's teardown.
 */

import { afterEach, expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { DeclinedEditNotice, declinedEditWords } from "./DeclinedEditNotice";
import { clearDeclinedEdit, type DeclinedNotice, noteDeclinedEdit } from "./declined-edit";
import type { EditDeclined } from "./editor";

/** The callbacks a document view hands its editor, and the teardown that clears its notice. */
interface DocumentView {
  onEditDeclined(edit: EditDeclined): void;
  onBackstopTripped(): void;
  onLocalEdit(): void;
  destroyed(): void;
}

/** A document view's callbacks and teardown, as `ProofDocument` wires them. */
function documentView(): DocumentView {
  const owner = {};
  return {
    onEditDeclined: (edit: EditDeclined) => act(() => noteDeclinedEdit(owner, edit)),
    onBackstopTripped: () => act(() => noteDeclinedEdit(owner, UNSENT)),
    onLocalEdit: () => act(() => clearDeclinedEdit(owner)),
    destroyed: () => act(() => clearDeclinedEdit(owner)),
  };
}

const DELETION: EditDeclined = { kind: "deletion", node: "requirement" };
const MOVE: EditDeclined = { kind: "move", node: "check" };
const UNSENT: DeclinedNotice = { kind: "unsent" };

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

test("a declined Undo or Redo shows a notice naming the action and the block's type, in the same status element", () => {
  render(<DeclinedEditNotice />);
  const element = notice();
  const document = view();
  for (const [kind, action] of [
    ["undo", "Undo"],
    ["redo", "Redo"],
  ] as const) {
    document.onEditDeclined({ kind, node: "plan_task" });
    expect(notice()).toBe(element);
    expect(element.getAttribute("role")).toBe("status");
    expect(element.textContent).toContain(action);
    expect(element.textContent).toContain("plan task");
  }
  document.onLocalEdit();
  expect(element.textContent).toBe("");
});

test("a backstop's trip shows that the page's edits were not sent, in the same status element, until the next local edit", () => {
  render(<DeclinedEditNotice />);
  const element = notice();
  const document = view();
  document.onBackstopTripped();
  expect(notice()).toBe(element);
  expect(element.getAttribute("role")).toBe("status");
  expect(element.textContent).toBe(declinedEditWords(UNSENT));
  expect(element.textContent).toContain("not sent");
  expect(element.textContent).toContain("can show but not create");
  document.onLocalEdit();
  expect(element.textContent).toBe("");
});
