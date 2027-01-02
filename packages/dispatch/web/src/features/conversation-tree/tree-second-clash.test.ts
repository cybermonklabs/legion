import { afterEach, expect, test } from "bun:test";

import { tick } from "../../__tests__/fake-clock";
import { ApiError } from "../../api/client";
import { resetTreeLineStores } from "./tree-line-store";
import { KINDS, onIssue, openSaved, SAVED, type Server, settleAll } from "./tree-tab-fixtures";
import { TREE_WORDS } from "./tree-words";

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

const otherWrites = (server: Server, text: string) => {
  const row = server.rows.get(SAVED);
  if (row !== undefined) Object.assign(row, { revision: row.revision + 1, text });
};

for (const kind of KINDS) {
  test(`words typed again over a refused edit of a saved ${kind} do not replace what somebody stored after that`, () =>
    onIssue(async (server, tab) => {
      const own = tab();
      const key = openSaved(own);
      otherWrites(server, "Their first");
      own.write(key, "Mine");
      await tick(25);
      own.read();
      await tick(25);
      expect(own.line(key)?.failed).toBe(TREE_WORDS.notes.textChanged);
      own.type(key, "Mine revised");
      otherWrites(server, "Their second");
      own.read();
      await tick(25);
      own.leave(key);
      await settleAll(server, [own]);
      expect(server.rows.get(SAVED)?.text).toBe("Their second");
      expect(own.line(key)?.failed).toBe(TREE_WORDS.notes.textChanged);
    }, kind));
}

for (const kind of ["post", "question"] as const) {
  test(`the newer words of a saved ${kind} go out when a gateway refuses the older ones before the server looks up their key`, () =>
    onIssue(async (server, tab) => {
      const own = tab();
      const key = openSaved(own);
      server.state.network = "cut";
      own.write(key, "An overlong draft");
      await tick(100);
      server.state.network = "up";
      server.state.watch = ({ words }) => {
        server.state.refuse =
          words === "An overlong draft"
            ? new ApiError(
                413,
                { code: "CAP_EXCEEDED", error: "Too long." } as never,
                undefined,
                undefined,
                true
              )
            : undefined;
      };
      own.write(key, "OK");
      await settleAll(server, [own]);
      expect(server.rows.get(SAVED)?.text).toBe("OK");
    }, kind));
}
