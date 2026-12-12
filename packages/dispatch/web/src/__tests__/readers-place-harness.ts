import { appKeymap } from "@legion/design/shell/keymap";

/** The page's own shortcuts, as the issue page registers them (`IssuePage.tsx`): `s` focuses the
 *  issue's Status, which scrolls the page to it, `1` writes the priority, and `t c` switches to
 *  the Conversation tab. Registered in the application's registry, which is the one the table of
 *  the reader's inputs reads (`effectOf`, `@legion/design/shell/keymap`); no binding runs anything,
 *  as no row needs one to. Returns the unregister, which a suite calls after its last row. */
export function bindTheIssuePagesKeys(): () => void {
  return appKeymap.register("global", [
    { effect: "moves the reader", id: "status", keys: "s", label: "Focus the status", run() {} },
    { effect: "moves nothing", id: "set-priority", keys: "1", label: "Set priority", run() {} },
    {
      effect: "moves the reader",
      id: "tab-conversation",
      keys: "t c",
      label: "Conversation tab",
      run() {},
    },
  ]);
}
