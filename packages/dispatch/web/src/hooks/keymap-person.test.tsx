import { expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";

import { appKeymap, KeymapPersonContext, useKeymap } from "./keymap";
import type { PersonKeys } from "./keymap-catalogue";

function press(key: string, init: KeyboardEventInit = {}): void {
  appKeymap.handleKeyDown(new KeyboardEvent("keydown", { cancelable: true, key, ...init }));
}

test("a catalogue action runs once for a held key unless the catalogue says it repeats", () => {
  let created = 0;
  const view = renderHook(() =>
    useKeymap("global", [
      { action: "global.create", effect: "moves the reader", run: () => (created += 1) },
    ])
  );
  try {
    press("c", { code: "KeyC" });
    press("c", { code: "KeyC", repeat: true });
    press("c", { code: "KeyC", repeat: true });
    expect(created).toBe(1);
  } finally {
    view.unmount();
  }
});

test("a catalogue action takes the keys a person gave it, and its default key no longer runs it", () => {
  let created = 0;
  const personKeys: PersonKeys = { "global.create": ["n", "Shift+N"] };
  const view = renderHook(
    () =>
      useKeymap("global", [
        { action: "global.create", effect: "moves the reader", run: () => (created += 1) },
      ]),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <KeymapPersonContext
          value={{ change: () => {}, login: "alice", personKeys, resetAll: () => {} }}
        >
          {children}
        </KeymapPersonContext>
      ),
    }
  );
  try {
    press("c");
    expect(created).toBe(0);
    press("n");
    press("N", { shiftKey: true });
    expect(created).toBe(2);
    expect(appKeymap.describe().find((entry) => entry.id === "create")).toEqual({
      enabled: true,
      id: "create",
      keys: ["n", "Shift+N"],
      label: "Create issue",
      scope: "global",
    });
  } finally {
    view.unmount();
  }
});
