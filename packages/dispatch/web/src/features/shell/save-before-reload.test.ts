// A reload the page starts waits until the input of every open document is a saved row, or the
// store refused it and the page shows it as not saved, and then reloads.
import { afterEach, expect, spyOn, test } from "bun:test";
import { unsavedInputOf } from "@legion/proof-editor/editing-session";

import { type HeldSession, heldSession } from "../../__tests__/held-session";
import { reloadAfterSave } from "./save-before-reload";

const opened: HeldSession[] = [];
afterEach(() => {
  for (const session of opened.splice(0)) session.close();
});

test("reloadAfterSave reloads only once the save of every open document has settled", async () => {
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  try {
    const first = heldSession("artifact-reload-first");
    const second = heldSession("artifact-reload-second");
    opened.push(first, second);

    const reloading = reloadAfterSave();
    expect({ first: first.asked(), second: second.asked() }).toEqual({ first: 1, second: 1 });
    first.answer({ unsaved: [] });
    await Promise.resolve();
    expect(reload, "one document's save is still out").not.toHaveBeenCalled();

    // A refused row stays shown as not saved; the reload goes ahead.
    second.answer({ unsaved: [{ from: 1, text: "refused", to: 1 }] });
    await reloading;

    expect(reload).toHaveBeenCalledTimes(1);
    expect(unsavedInputOf("artifact-reload-second").map((entry) => entry.text)).toEqual([
      "refused",
    ]);
  } finally {
    reload.mockRestore();
  }
});
