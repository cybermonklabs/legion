import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { unsavedInputOf } from "@legion/proof-editor/editing-session";
import {
  installPagehideSave,
  UNLOAD_FALLBACK_PREFIX,
  type UnloadRow,
} from "@legion/proof-editor/unload-fallback";

import { realClock, settle } from "../../__tests__/fake-clock";
import { type HeldSession, heldSession } from "../../__tests__/held-session";
import { reloadAfterSave, reloadUnlessUnsaved } from "./save-before-reload";
import { DOCUMENT_PLACE, holdKeysOfALostText } from "./typing-hold";

const opened: HeldSession[] = [];
afterEach(() => {
  for (const session of opened.splice(0)) session.close();
});

function keptKeysOf(artifactId: string): string[] {
  const keys: string[] = [];
  for (let index = 0; index < window.localStorage.length; index += 1) {
    const key = window.localStorage.key(index);
    if (key?.startsWith(UNLOAD_FALLBACK_PREFIX) && key.includes(`:${artifactId}:`)) keys.push(key);
  }
  return keys;
}

test("reloadAfterSave reloads only once the save of every open document has settled", async () => {
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  try {
    const first = heldSession("artifact-reload-first");
    const second = heldSession("artifact-reload-second");
    opened.push(first, second);

    const reloading = reloadAfterSave();
    expect({ first: first.asked(), second: second.asked() }).toEqual({ first: 1, second: 1 });
    first.answer({ unsaved: [] });
    await settle();
    expect(reload, "one document's save is still out").not.toHaveBeenCalled();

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

test("reloadAfterSave reloads at the bound when the store never answers, and the pagehide keeps the input", async () => {
  const row: UnloadRow = {
    artifactId: "artifact-store-never-answers",
    at: 1_800_000_000_000,
    clientId: 7,
    deletes: 0,
    document: undefined,
    login: "alice",
    update: Uint8Array.of(1, 2, 3),
  };
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const save = heldSession(row.artifactId, [row]);
  opened.push(save);
  installPagehideSave();
  jest.useFakeTimers();
  try {
    const reloading = reloadAfterSave();
    jest.advanceTimersByTime(4_999);
    await settle();
    expect(reload, "the reload waits while the bound runs").not.toHaveBeenCalled();

    jest.advanceTimersByTime(1);
    await reloading;
    expect(reload).toHaveBeenCalledTimes(1);
    expect(save.asked(), "the store has still not answered").toBe(1);

    window.dispatchEvent(new Event("pagehide"));
    expect(keptKeysOf(row.artifactId)).toHaveLength(1);
  } finally {
    window.dispatchEvent(new Event("pageshow"));
    for (const key of keptKeysOf(row.artifactId)) window.localStorage.removeItem(key);
    realClock();
    reload.mockRestore();
  }
});

for (const [name, reloads] of [
  ["reloadAfterSave", reloadAfterSave],
  ["reloadUnlessUnsaved", reloadUnlessUnsaved],
] as const) {
  test(`${name} keeps the hold of a person who has the cursor in a document`, async () => {
    const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
    const stop = holdKeysOfALostText();
    const place = document.body.appendChild(document.createElement("section"));
    place.setAttribute(DOCUMENT_PLACE, "artifact-1");
    const text = place.appendChild(document.createElement("div"));
    text.className = "ProseMirror";
    text.contentEditable = "true";
    text.tabIndex = 0;
    try {
      text.focus();
      await reloads();
      expect(reload).toHaveBeenCalledTimes(1);
      window.dispatchEvent(new Event("pagehide"));
      expect(window.sessionStorage.getItem("dispatch.typing-hold")).toContain("artifact-1");
    } finally {
      window.dispatchEvent(new Event("pageshow"));
      stop();
      place.remove();
      window.sessionStorage.clear();
      reload.mockRestore();
    }
  });
}
