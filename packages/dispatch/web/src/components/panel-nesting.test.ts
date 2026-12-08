import { expect, test } from "bun:test";

import { closeUnderDialogs, dialogOwnsFocus } from "./panel-nesting";

/** A button named `name`. */
function button(name: string): HTMLButtonElement {
  const made = document.createElement("button");
  made.type = "button";
  made.textContent = name;
  return made;
}

/** A box holding `children`. */
function box(...children: Element[]): HTMLDivElement {
  const made = document.createElement("div");
  made.append(...children);
  return made;
}

/**
 * A palette on the page, drawn inside a More panel, with its field and its Filter trigger; the
 * Filter panel that trigger opens and the Status list opened from inside that panel, each
 * portalled to the body as `AnchoredPanel` portals a panel; the More panel's own Snooze, and the
 * Labels list opened from inside it; and a control of the page's own. Each panel is counted among
 * the open panels (`closeUnderDialogs`), with the panels opened from inside it, until `remove`,
 * which also takes every element off the page.
 */
function stage() {
  const field = document.createElement("input");
  const filterTrigger = button("Filter");
  const palette = box(field, filterTrigger);
  const snooze = button("Snooze");
  const labelsTrigger = button("Labels");
  const more = box(snooze, labelsTrigger, palette);
  const bug = button("bug");
  const labels = box(bug);
  const author = button("Author");
  const statusTrigger = button("Status");
  const filter = box(author, statusTrigger);
  const todo = button("Todo");
  const status = box(todo);
  const moreTrigger = button("More");
  const elsewhere = button("Elsewhere");
  const page = box(moreTrigger, elsewhere);
  const drawn = [page, more, labels, filter, status];
  document.body.append(...drawn);
  const stops = [
    closeUnderDialogs(more, { current: moreTrigger }, new Set([labels]), () => {}),
    closeUnderDialogs(labels, { current: labelsTrigger }, new Set(), () => {}),
    closeUnderDialogs(filter, { current: filterTrigger }, new Set([status]), () => {}),
    closeUnderDialogs(status, { current: statusTrigger }, new Set(), () => {}),
  ];
  return {
    author,
    bug,
    elsewhere,
    field,
    filterTrigger,
    labelsTrigger,
    palette,
    remove: () => {
      for (const stop of stops) stop();
      for (const element of drawn) element.remove();
    },
    snooze,
    todo,
  };
}

test("no focus, the body, and an element on no page are no dialog's", () => {
  const staged = stage();
  try {
    expect(dialogOwnsFocus(staged.palette, null), "no focus").toBe(false);
    expect(dialogOwnsFocus(staged.palette, document.body), "the body").toBe(false);
    expect(dialogOwnsFocus(staged.palette, button("Gone")), "an element on no page").toBe(false);
    const gone = button("Gone");
    const goneDialog = box(gone);
    expect(dialogOwnsFocus(goneDialog, gone), "an element of a dialog on no page").toBe(false);
  } finally {
    staged.remove();
  }
});

test("a focus inside the dialog's element is the dialog's", () => {
  const staged = stage();
  try {
    expect(dialogOwnsFocus(staged.palette, staged.palette), "the dialog's element").toBe(true);
    expect(dialogOwnsFocus(staged.palette, staged.field), "the dialog's field").toBe(true);
    expect(dialogOwnsFocus(staged.palette, staged.filterTrigger), "the Filter trigger").toBe(true);
  } finally {
    staged.remove();
  }
});

// A panel opened from inside a dialog is portalled to the body, outside the dialog's element, and
// so is a panel opened from inside that one, whose anchor is in the first panel rather than in the
// dialog; each is the dialog's own.
test("a focus in a panel anchored inside the dialog, or in a panel opened from inside that one, is the dialog's", () => {
  const staged = stage();
  try {
    expect(staged.palette.contains(staged.author)).toBe(false);
    expect(staged.palette.contains(staged.todo)).toBe(false);
    expect(dialogOwnsFocus(staged.palette, staged.author), "Author, in Filter's panel").toBe(true);
    expect(dialogOwnsFocus(staged.palette, staged.todo), "Todo, in the Status list").toBe(true);
  } finally {
    staged.remove();
  }
});

// The panel a dialog is drawn inside, and a panel opened from inside that one, stay open under the
// dialog (`staysOpenUnder`), but neither is the dialog's: their anchors are outside it.
test("a focus in the panel a dialog is drawn inside, or in another panel opened from that one, is not the dialog's", () => {
  const staged = stage();
  try {
    expect(dialogOwnsFocus(staged.palette, staged.snooze), "Snooze, in the More panel").toBe(false);
    expect(dialogOwnsFocus(staged.palette, staged.labelsTrigger), "the Labels trigger").toBe(false);
    expect(dialogOwnsFocus(staged.palette, staged.bug), "bug, in the Labels list").toBe(false);
  } finally {
    staged.remove();
  }
});

test("a focus on a control of the page is not the dialog's", () => {
  const staged = stage();
  try {
    expect(dialogOwnsFocus(staged.palette, staged.elsewhere)).toBe(false);
  } finally {
    staged.remove();
  }
});
